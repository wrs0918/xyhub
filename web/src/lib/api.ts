import type {
  Account,
  AccountKeepaliveResponse,
  AccountPatchPayload,
  AccountVerifyResult,
  AiCopyResponse,
  AiCsConfig,
  AiCsConfigPatch,
  AiCsTestPayload,
  AiCsTestResponse,
  AiModelsRequest,
  AiModelsResponse,
  AiTestRequest,
  AiTestResponse,
  AppSettings,
  AuditInsightsResult,
  AuthMeResponse,
  AutopilotOpportunitiesResponse,
  AutopilotScanResponse,
  AutoReplyRule,
  AutoReplyRuleInput,
  BrowserInteractiveState,
  BrowserKeeperStatus,
  BrowserRefreshResponse,
  BrowserSessionActionPayload,
  ChannelConfig,
  ChannelConfigInput,
  ChannelSyncLog,
  ChannelSyncResponse,
  ChatMessageRecord,
  ComplianceRule,
  ComplianceRuleUpsertInput,
  ComplianceScanResult,
  ImageOCRScanResponse,
  ConversationAiPauseResponse,
  CookieCloudCredentialsResponse,
  CookieCloudPullRequest,
  CookieCloudPullResponse,
  DashboardData,
  DeliveryProduct,
  DeliveryProductInput,
  EvidencePack,
  ExposureInsightsResponse,
  InventoryImportResponse,
  InventoryListResponse,
  ItemEditPayload,
  ItemEditResponse,
  ItemSyncResponse,
  KeywordProbeResult,
  ListingDraft,
  ListingInputPayload,
  ListingPublishResponse,
  MarketSearchResponse,
  PriceSuggestRequest,
  PriceSuggestResponse,
  MediaUploadResponse,
  NotificationChannelUpdatePayload,
  NotificationChannelUpdateResponse,
  NotificationChannelsResponse,
  NotificationLogEntry,
  OpenConversationPayload,
  OpenConversationResponse,
  OrderActionResponse,
  OrderCostUpdatePayload,
  OrderCostUpdateResponse,
  OrderLogsResponse,
  OrderNudgeRequest,
  OrderNudgeResponse,
  OrderOperationLogEntry,
  OrderRecord,
  OrderReleaseStockResponse,
  OrdersSummaryResponse,
  OrderSyncResponse,
  PolishBatchResponse,
  PresetPublishResponse,
  ProductDeliveryTestResponse,
  ProductPriceSyncResponse,
  ProductSupplierBinding,
  ProductSupplierBindingInput,
  ProductSupplierBindingVerifyResponse,
  ProfitAnalytics,
  PublicReloginInfo,
  QrPollResponse,
  QrStartResponse,
  RedeemCode,
  RedeemCodeBatchInput,
  RedeemResult,
  RelistExecuteRequest,
  RelistExecuteResponse,
  RelistPreviewRequest,
  RelistPreviewResponse,
  ReloginLinkResponse,
  SettingsPatchPayload,
  SpecMapping,
  SpecMappingInput,
  StockDedupResponse,
  StockImportDryRunResponse,
  StockImportPayload,
  StockPurgePayload,
  StockPurgeResponse,
  SupplierAdapterPreset,
  SupplierInput,
  SupplierProductDetailResponse,
  SupplierReconcileResponse,
  SupplierRecord,
  SupplierTestResponse,
  SyncOrdersCostResponse,
  TestSingleChannelResponse,
  WatchdogApplyStrategyRequest,
  WatchdogApplyStrategyResponse,
  WatchdogStatus,
  XianyuAddress,
  XianyuCategory,
  XianyuItem,
} from '@/types/index'
import { resolveMediaUrl } from '@/lib/utils'

let csrfToken = ''

export function setCsrf(value: string) {
  csrfToken = value || ''
}

export function getCsrf() {
  return csrfToken
}

export const DEFAULT_API_TIMEOUT_MS = 30_000
export const LONG_API_TIMEOUT_MS = 120_000

export class ApiError extends Error {
  readonly status: number
  readonly payload: unknown

  constructor(message: string, status: number, payload: unknown = null) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.payload = payload
  }
}

export type RequestOptions = Omit<RequestInit, 'body'> & {
  body?: unknown
  timeoutMs?: number
}

function buildRequestSignal(
  externalSignal: AbortSignal | null | undefined,
  timeoutMs: number
): { signal: AbortSignal | undefined; cleanup: () => void } {
  if (timeoutMs <= 0) {
    return { signal: externalSignal ?? undefined, cleanup: () => {} }
  }
  if (typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function') {
    const timeoutSignal = AbortSignal.timeout(timeoutMs)
    if (!externalSignal) {
      return { signal: timeoutSignal, cleanup: () => {} }
    }
    if (typeof AbortSignal.any === 'function') {
      return { signal: AbortSignal.any([externalSignal, timeoutSignal]), cleanup: () => {} }
    }
  }
  const controller = new AbortController()
  const onExternalAbort = () => controller.abort(externalSignal?.reason)
  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort(externalSignal.reason)
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true })
    }
  }
  const timer = setTimeout(() => {
    controller.abort(new DOMException('请求超时', 'TimeoutError'))
  }, timeoutMs)
  return {
    signal: controller.signal,
    cleanup: () => {
      clearTimeout(timer)
      if (externalSignal) {
        externalSignal.removeEventListener('abort', onExternalAbort)
      }
    },
  }
}

async function parseResponsePayload(response: Response): Promise<unknown> {
  if (
    response.status === 204 ||
    response.status === 205 ||
    response.headers.get('content-length') === '0'
  ) {
    return undefined
  }
  const rawText = await response.text().catch(() => '')
  if (!rawText.trim()) {
    return undefined
  }
  const contentType = (response.headers.get('content-type') || '').toLowerCase()
  const looksJson =
    contentType.includes('application/json') ||
    contentType.includes('+json') ||
    rawText.trimStart().startsWith('{') ||
    rawText.trimStart().startsWith('[')
  if (looksJson) {
    try {
      return JSON.parse(rawText) as unknown
    } catch {
      return rawText
    }
  }
  return rawText
}

function formatErrorPayload(payload: unknown, status: number): string {
  if (payload && typeof payload === 'object') {
    const record = payload as Record<string, unknown>
    if (typeof record.detail === 'string' && record.detail.trim()) {
      return record.detail
    }
    if (Array.isArray(record.detail) && record.detail.length > 0) {
      return record.detail
        .map((item) => {
          if (item && typeof item === 'object') {
            const entry = item as Record<string, unknown>
            const loc = Array.isArray(entry.loc) ? entry.loc.slice(1).join('.') : ''
            const msg = typeof entry.msg === 'string' ? entry.msg : JSON.stringify(item)
            return loc ? `${loc}: ${msg}` : msg
          }
          return String(item)
        })
        .join('；')
    }
    if (typeof record.message === 'string' && record.message.trim()) {
      return record.message
    }
    if (typeof record.error === 'string' && record.error.trim()) {
      return record.error
    }
  }
  return `请求失败（HTTP ${status}）`
}

export function buildChatMediaUrl(rawUrl: string): string {
  const trimmed = (rawUrl || '').trim()
  if (!trimmed) return ''
  if (
    trimmed.startsWith('http://') ||
    trimmed.startsWith('https://') ||
    trimmed.startsWith('//')
  ) {
    const normalized = trimmed.startsWith('//') ? `https:${trimmed}` : trimmed
    return `/api/chat/media?url=${encodeURIComponent(normalized)}`
  }
  return resolveMediaUrl(trimmed)
}

export function buildQuery(
  params: Record<string, string | number | boolean | null | undefined>
): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== null && value !== '') {
      search.set(key, String(value))
    }
  }
  const str = search.toString()
  return str ? `?${str}` : ''
}

export async function api<T = unknown>(
  path: string,
  options: RequestOptions = {},
  retriedCsrf = false
): Promise<T> {
  const method = (options.method || 'GET').toUpperCase()
  const isFormData = typeof FormData !== 'undefined' && options.body instanceof FormData
  const headers: Record<string, string> = {
    ...(csrfToken ? { 'X-CSRF-Token': csrfToken } : {}),
  }
  if (!isFormData && options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
  }
  if (options.headers) {
    const extra = new Headers(options.headers)
    extra.forEach((value, key) => {
      headers[key] = value
    })
  }

  const { timeoutMs = DEFAULT_API_TIMEOUT_MS, signal: externalSignal, ...fetchOptions } = options
  const { signal, cleanup } = buildRequestSignal(externalSignal, timeoutMs)

  let response: Response
  try {
    response = await fetch(`/api${path}`, {
      ...fetchOptions,
      method,
      credentials: 'same-origin',
      headers,
      signal,
      body:
        options.body === undefined
          ? undefined
          : isFormData
            ? (options.body as FormData)
            : JSON.stringify(options.body),
    })
  } catch (err) {
    if (
      !externalSignal?.aborted &&
      err instanceof DOMException &&
      err.name === 'TimeoutError'
    ) {
      throw new ApiError('请求超时，请检查网络或稍后重试', 408, null)
    }
    throw err
  } finally {
    cleanup()
  }

  if (!response.ok) {
    const isPublicPath = path.startsWith('/public/')
    if (
      response.status === 401 &&
      !isPublicPath &&
      path !== '/auth/login' &&
      path !== '/auth/me'
    ) {
      window.dispatchEvent(new Event('unauthorized'))
    }
    // Refresh CSRF token once via /auth/me on 403 for mutating requests
    if (
      response.status === 403 &&
      !retriedCsrf &&
      !isPublicPath &&
      method !== 'GET' &&
      method !== 'HEAD' &&
      path !== '/auth/login' &&
      path !== '/auth/me'
    ) {
      try {
        const meRes = await fetch('/api/auth/me', {
          credentials: 'same-origin',
          signal:
            typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function'
              ? AbortSignal.timeout(10_000)
              : undefined,
        })
        if (meRes.status === 401) {
          window.dispatchEvent(new Event('unauthorized'))
        } else if (meRes.ok) {
          const meData = (await parseResponsePayload(meRes)) as Partial<AuthMeResponse> | undefined
          if (meData && typeof meData === 'object' && meData.csrf_token && meData.csrf_token !== csrfToken) {
            setCsrf(meData.csrf_token)
            return api<T>(path, options, true)
          }
        }
      } catch {
        // Fall through to error handling
      }
    }
    const errPayload = await parseResponsePayload(response).catch(() => null)
    throw new ApiError(formatErrorPayload(errPayload, response.status), response.status, errPayload)
  }

  return (await parseResponsePayload(response)) as T
}

export interface ChatSyncState {
  account_id: number
  status: 'idle' | 'running' | 'done' | 'error' | 'paused_risk' | 'cancelled' | string
  mode?: string
  phase?: string
  conversations_total?: number
  conversations_done?: number
  messages_imported?: number
  messages_skipped?: number
  percent?: number
  started_at?: string | null
  finished_at?: string | null
  last_success_at?: string | null
  last_incremental_at?: string | null
  error?: string
  risk_paused_until?: string | null
}

export interface HistorySyncCounts {
  total?: number
  fetched?: number
  inserted?: number
  updated?: number
  pages?: number
  items_total?: number
  items_synced?: number
  items_online?: number
  items_auditing?: number
  items_offline?: number
  items_sold?: number
  items_draft?: number
}

export interface HistorySyncState {
  account_id: number
  running: boolean
  status: 'idle' | 'running' | 'success' | 'failed' | 'paused_risk' | string
  scope?: 'all' | 'items' | 'orders' | string
  mode?: 'full' | 'incremental' | string
  phase?: 'idle' | 'items' | 'orders_discover' | 'orders_hydrate' | 'done' | string
  percent?: number
  counts?: HistorySyncCounts
  started_at?: string | null
  finished_at?: string | null
  last_sync_at?: string | null
  last_full_sync_at?: string | null
  risk_paused_until?: string | null
  error?: string
  message?: string
}

function normalizeAiCsConfig(raw: Record<string, unknown>): AiCsConfig {
  return {
    ai_enabled: raw.ai_enabled !== undefined ? Boolean(raw.ai_enabled) : undefined,
    ai_api_key_set:
      raw.ai_api_key_set !== undefined ? Boolean(raw.ai_api_key_set) : undefined,
    ai_base_url: typeof raw.ai_base_url === 'string' ? raw.ai_base_url : undefined,
    ai_model: typeof raw.ai_model === 'string' ? raw.ai_model : undefined,
    ai_proxy_url: typeof raw.ai_proxy_url === 'string' ? raw.ai_proxy_url : undefined,
    ai_cs_enabled: Boolean(raw.ai_cs_enabled ?? raw.enabled ?? false),
    ai_cs_system_prompt: String(raw.ai_cs_system_prompt ?? raw.system_prompt ?? ''),
    default_system_prompt:
      typeof raw.default_system_prompt === 'string'
        ? raw.default_system_prompt
        : undefined,
    ai_cs_bargain_enabled: Boolean(raw.ai_cs_bargain_enabled ?? false),
    ai_cs_takeover_pause_minutes: Number(
      raw.ai_cs_takeover_pause_minutes ?? raw.takeover_pause_minutes ?? 30
    ),
  }
}

function normalizeInventoryImport(raw: Record<string, unknown>): InventoryImportResponse {
  const added = Number(raw.imported ?? raw.added ?? 0)
  const skipped = Number(raw.skipped_duplicates ?? raw.skipped ?? 0)
  const available = Number(raw.available_count ?? raw.available ?? 0)
  return {
    added,
    imported: added,
    skipped_duplicates: skipped,
    available,
    available_count: available,
    ...(raw.dry_run !== undefined ? { dry_run: Boolean(raw.dry_run) } : {}),
    ...(raw.total_lines !== undefined ? { total_lines: Number(raw.total_lines) } : {}),
    ...(raw.intra_duplicates !== undefined
      ? { intra_duplicates: Number(raw.intra_duplicates) }
      : {}),
    ...(raw.existing_available_conflicts !== undefined
      ? { existing_available_conflicts: Number(raw.existing_available_conflicts) }
      : {}),
    ...(raw.existing_locked_conflicts !== undefined
      ? { existing_locked_conflicts: Number(raw.existing_locked_conflicts) }
      : {}),
    ...(raw.existing_consumed_conflicts !== undefined
      ? { existing_consumed_conflicts: Number(raw.existing_consumed_conflicts) }
      : {}),
    ...(raw.existing_conflicts !== undefined
      ? { existing_conflicts: Number(raw.existing_conflicts) }
      : {}),
    ...(raw.net_importable !== undefined ? { net_importable: Number(raw.net_importable) } : {}),
  }
}

function normalizeStockDryRun(raw: Record<string, unknown>): StockImportDryRunResponse {
  const existingAvail = Number(raw.existing_available_conflicts ?? 0)
  const existingLocked = Number(raw.existing_locked_conflicts ?? 0)
  const existingConsumed = Number(raw.existing_consumed_conflicts ?? 0)
  const existingTotal =
    raw.existing_conflicts !== undefined
      ? Number(raw.existing_conflicts)
      : existingAvail + existingLocked + existingConsumed
  return {
    dry_run: Boolean(raw.dry_run ?? true),
    total_lines: Number(raw.total_lines ?? 0),
    intra_duplicates: Number(raw.intra_duplicates ?? 0),
    existing_available_conflicts: existingAvail,
    existing_locked_conflicts: existingLocked,
    existing_consumed_conflicts: existingConsumed,
    existing_conflicts: existingTotal,
    net_importable: Number(raw.net_importable ?? 0),
    available: Number(raw.available ?? raw.available_count ?? 0),
  }
}

export const apiClient = {
  // Auth
  me: () => api<AuthMeResponse>('/auth/me'),
  login: (username: string, password: string) =>
    api<{ ok?: boolean; username: string; csrf_token: string }>('/auth/login', {
      method: 'POST',
      body: { username, password },
    }),
  logout: () => api<{ ok: boolean }>('/auth/logout', { method: 'POST' }),
  changePassword: (current_password: string, new_password: string) =>
    api<{ ok: boolean; message?: string }>('/auth/password', {
      method: 'POST',
      body: { current_password, new_password },
    }),

  // Dashboard & Settings
  dashboard: () => api<DashboardData>('/dashboard'),
  touchSync: () => api<{ ok: boolean; triggered: number[] }>('/sync/touch', { method: 'POST' }),
  getSettings: () => api<AppSettings>('/settings'),
  patchSettings: (body: SettingsPatchPayload) =>
    api<AppSettings>('/settings', { method: 'PATCH', body }),
  testNotify: (message?: string) =>
    api<{ ok: boolean; detail: string }>('/settings/test-notify', {
      method: 'POST',
      body: message ? { message } : {},
    }),
  testAiConnection: (body: AiTestRequest = {}) =>
    api<AiTestResponse>('/ai/test', {
      method: 'POST',
      body,
    }),
  listAiModels: (body: AiModelsRequest = {}) =>
    api<AiModelsResponse>('/ai/models', {
      method: 'POST',
      body,
    }),

  // Accounts
  listAccounts: () => api<Account[]>('/accounts'),
  createAccount: (nickname: string, cookie: string) =>
    api<Account>('/accounts', { method: 'POST', body: { nickname, cookie } }),
  patchAccount: (id: number, body: AccountPatchPayload) =>
    api<Account>(`/accounts/${id}`, { method: 'PATCH', body }),
  replaceCookie: (id: number, cookie: string, nickname?: string) =>
    api<Account>(`/accounts/${id}/cookie`, {
      method: 'PUT',
      body: nickname !== undefined ? { cookie, nickname } : { cookie },
    }),
  deleteAccount: (id: number) =>
    api<{ ok: boolean }>(`/accounts/${id}`, { method: 'DELETE' }),
  verifyAccount: (id: number) =>
    api<AccountVerifyResult>(`/accounts/${id}/verify`, { method: 'POST' }),
  keepaliveAccount: (id: number) =>
    api<AccountKeepaliveResponse>(`/accounts/${id}/keepalive`, { method: 'POST' }),
  createReloginLink: (id: number) =>
    api<ReloginLinkResponse>(`/accounts/${id}/relogin-link`, { method: 'POST' }),
  getPublicReloginInfo: (token: string) =>
    api<PublicReloginInfo>(`/public/relogin/${encodeURIComponent(token)}`),
  startPublicReloginQr: (token: string) =>
    api<QrStartResponse>(`/public/relogin/${encodeURIComponent(token)}/qr/start`, {
      method: 'POST',
    }),
  pollPublicReloginQr: (token: string, sessionId: string) =>
    api<QrPollResponse>(`/public/relogin/${encodeURIComponent(token)}/qr/poll`, {
      method: 'POST',
      body: { session_id: sessionId },
    }),
  startQrLogin: () => api<QrStartResponse>('/accounts/qr/start', { method: 'POST' }),
  pollQrLogin: (sessionId: string) =>
    api<QrPollResponse>(`/accounts/qr/${encodeURIComponent(sessionId)}/poll`),

  // Persistent Chromium Session Keeper
  getBrowserKeeperStatus: () => api<BrowserKeeperStatus>('/browser-keeper/status'),
  refreshAccountBrowser: (id: number) =>
    api<BrowserRefreshResponse>(`/accounts/${id}/browser/refresh`, {
      method: 'POST',
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  startBrowserSession: (id: number, body: { url?: string } = {}) =>
    api<BrowserInteractiveState>(`/accounts/${id}/browser/session/start`, {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  getBrowserSessionScreenshot: (id: number) =>
    api<BrowserInteractiveState>(`/accounts/${id}/browser/session/screenshot`),
  sendBrowserSessionAction: (id: number, body: BrowserSessionActionPayload) =>
    api<BrowserInteractiveState>(`/accounts/${id}/browser/session/action`, {
      method: 'POST',
      body,
    }),
  stopBrowserSession: (id: number) =>
    api<{ ok: boolean }>(`/accounts/${id}/browser/session/stop`, { method: 'POST' }),

  // Online/Offline Items
  listItems: (filters: { account_id?: number; status?: string; keyword?: string } = {}) =>
    api<XianyuItem[]>(`/items${buildQuery(filters)}`),
  syncAccountItems: (accountId: number, status: 'all' | 'online' | 'auditing' | 'offline' = 'all') =>
    api<ItemSyncResponse>(`/accounts/${accountId}/items/sync`, {
      method: 'POST',
      body: { status },
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  shelveItem: (itemId: string, account_id?: number) =>
    api<{ ok: boolean; status: string; message: string }>(
      `/items/${encodeURIComponent(itemId)}/shelve`,
      { method: 'POST', body: account_id ? { account_id } : {} }
    ),
  unshelveItem: (itemId: string, account_id?: number) =>
    api<{ ok: boolean; status: string; message: string }>(
      `/items/${encodeURIComponent(itemId)}/unshelve`,
      { method: 'POST', body: account_id ? { account_id } : {} }
    ),
  editItem: (itemId: string, body: ItemEditPayload) =>
    api<ItemEditResponse>(`/items/${encodeURIComponent(itemId)}`, {
      method: 'PATCH',
      body,
    }),
  polishItem: (itemId: string, account_id?: number) =>
    api<{ ok: boolean; message: string }>(
      `/items/${encodeURIComponent(itemId)}/polish`,
      { method: 'POST', body: account_id ? { account_id } : {} }
    ),
  probeRemovedItem: (itemId: string, account_id?: number) =>
    api<{ ok: boolean; item_id: string; reason: string; suspected: boolean; hint: string }>(
      `/items/${encodeURIComponent(itemId)}/probe-removed`,
      { method: 'POST', body: account_id ? { account_id } : {} }
    ),
  listAutomationRuns: (filters: {
    account_id?: number
    task_type?: string
    status?: string
    q?: string
    limit?: number
  } = {}) =>
    api<import('@/types/index').AutomationRunsResponse>(
      `/automation/runs${buildQuery(filters)}`
    ),
  scanComplianceImages: (payload: { image_urls?: string[]; item_id?: string }) =>
    api<{
      ok: boolean
      passed: boolean
      results: Array<{
        index: number
        url: string
        passed: boolean
        extracted_text?: string
        hits?: Array<{ word: string; category: string; severity: string }>
        message?: string
      }>
      message?: string
    }>('/compliance/scan-images', { method: 'POST', body: payload, timeoutMs: LONG_API_TIMEOUT_MS }),
  deleteItem: (itemId: string, account_id?: number) =>
    api<{ ok: boolean; message: string }>(
      `/items/${encodeURIComponent(itemId)}${buildQuery({ account_id })}`,
      { method: 'DELETE' }
    ),
  bindItemProduct: (itemId: string, product_id: number | null, account_id?: number) =>
    api<{ ok: boolean; item_id: string; product_id: number | null }>(
      `/items/${encodeURIComponent(itemId)}/bind`,
      { method: 'POST', body: { product_id, ...(account_id ? { account_id } : {}) } }
    ),

  // Publishing, Media, AI Copy & Market Search
  uploadMedia: (file: File) => {
    const form = new FormData()
    form.append('file', file)
    return api<MediaUploadResponse>('/media/upload', {
      method: 'POST',
      body: form,
      timeoutMs: LONG_API_TIMEOUT_MS,
    })
  },
  listCategories: () => api<XianyuCategory[]>('/xianyu/categories'),
  searchAddresses: (keywords: string, account_id?: number) =>
    api<XianyuAddress[]>(`/xianyu/addresses${buildQuery({ keywords, account_id })}`),
  generateAiCopy: (body: { keyword: string; notes?: string; price_cny?: number }) =>
    api<AiCopyResponse>('/ai/generate', {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  searchMarket: (keyword: string, account_id?: number) =>
    api<MarketSearchResponse>(`/market/search${buildQuery({ account_id })}`, {
      method: 'POST',
      body: { keyword },
    }),
  suggestPrice: (body: PriceSuggestRequest) =>
    api<PriceSuggestResponse>('/market/price-suggest', {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  listListings: () => api<ListingDraft[]>('/listings'),
  createListing: (body: ListingInputPayload) =>
    api<ListingDraft>('/listings', { method: 'POST', body }),
  patchListing: (id: number, body: Partial<ListingInputPayload>) =>
    api<ListingDraft>(`/listings/${id}`, { method: 'PATCH', body }),
  deleteListing: (id: number) =>
    api<{ ok: boolean }>(`/listings/${id}`, { method: 'DELETE' }),
  publishListing: (id: number, dry_run = false) =>
    api<ListingPublishResponse>(`/listings/${id}/publish`, {
      method: 'POST',
      body: { dry_run },
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  publishPreset: (
    id: number,
    body: { dry_run: boolean; account_id?: number; allow_duplicate?: boolean }
  ) =>
    api<PresetPublishResponse>(`/listings/${id}/publish`, {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),

  // Suppliers, Delivery Products & Card Stock
  listSupplierAdapters: () => api<SupplierAdapterPreset[]>('/supplier-adapters'),
  listSuppliers: () => api<SupplierRecord[]>('/suppliers'),
  createSupplier: (body: SupplierInput) =>
    api<SupplierRecord>('/suppliers', { method: 'POST', body }),
  patchSupplier: (id: number, body: SupplierInput) =>
    api<SupplierRecord>(`/suppliers/${id}`, { method: 'PATCH', body }),
  deleteSupplier: (id: number, force = false) =>
    api<{ ok: boolean }>(`/suppliers/${id}${buildQuery({ force: force ? 'true' : undefined })}`, {
      method: 'DELETE',
    }),
  testSupplier: (id: number) =>
    api<SupplierTestResponse>(`/suppliers/${id}/test`, { method: 'POST' }),
  getSupplierProduct: (supplierId: number, sku: string) =>
    api<SupplierProductDetailResponse>(
      `/suppliers/${supplierId}/products/${encodeURIComponent(sku)}?sku=${encodeURIComponent(sku)}`
    ),
  reconcileSupplierOrders: (id: number, body: { fx_rate?: number } = {}) =>
    api<SupplierReconcileResponse>(`/suppliers/${id}/reconcile`, {
      method: 'POST',
      body,
    }),
  listProducts: () => api<DeliveryProduct[]>('/products'),
  listProductsIncludingArchived: () =>
    api<DeliveryProduct[]>('/products?include_archived=1'),
  createProduct: (body: DeliveryProductInput) =>
    api<DeliveryProduct>('/products', { method: 'POST', body }),
  patchProduct: (id: number, body: Partial<DeliveryProductInput>) =>
    api<DeliveryProduct>(`/products/${id}`, { method: 'PATCH', body }),
  deleteProduct: (id: number) =>
    api<{ ok: boolean }>(`/products/${id}`, { method: 'DELETE' }),
  testProductDelivery: (id: number, amount_cny?: number) =>
    api<ProductDeliveryTestResponse>(`/products/${id}/test-delivery`, {
      method: 'POST',
      body: amount_cny !== undefined ? { amount_cny } : {},
    }),
  syncProductPrice: (id: number, price_cny: number) =>
    api<ProductPriceSyncResponse>(`/products/${id}/sync-price`, {
      method: 'POST',
      body: { price_cny },
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  listProductBindings: (productId: number) =>
    api<ProductSupplierBinding[]>(`/products/${productId}/bindings`),
  createProductBinding: (productId: number, body: ProductSupplierBindingInput) =>
    api<ProductSupplierBinding>(`/products/${productId}/bindings`, {
      method: 'POST',
      body,
    }),
  patchProductBinding: (
    productId: number,
    bindingId: number,
    body: Partial<ProductSupplierBindingInput>
  ) =>
    api<ProductSupplierBinding>(`/products/${productId}/bindings/${bindingId}`, {
      method: 'PATCH',
      body,
    }),
  deleteProductBinding: (productId: number, bindingId: number) =>
    api<{ ok: boolean; id: number }>(`/products/${productId}/bindings/${bindingId}`, {
      method: 'DELETE',
    }),
  verifyProductBinding: (productId: number, bindingId: number) =>
    api<ProductSupplierBindingVerifyResponse>(
      `/products/${productId}/bindings/${bindingId}/verify`,
      { method: 'POST', body: {} }
    ),
  listInventory: (
    filters: { product_id?: number; consumed?: boolean; status?: string } = {}
  ) => api<InventoryListResponse>(`/inventory${buildQuery(filters)}`),
  importInventory: (
    product_id: number,
    lines: string[],
    extra: { expires_at?: string | null; batch_tag?: string } = {}
  ) =>
    api<Record<string, unknown>>(`/products/${product_id}/stock`, {
      method: 'POST',
      body: {
        lines,
        ...(extra.expires_at ? { expires_at: extra.expires_at } : {}),
        ...(extra.batch_tag ? { batch_tag: extra.batch_tag } : {}),
        skip_duplicates: true,
      },
    }).then(normalizeInventoryImport),
  importProductStock: (productId: number, payload: StockImportPayload) =>
    api<Record<string, unknown>>(`/products/${productId}/stock`, {
      method: 'POST',
      body: {
        lines: payload.lines,
        ...(payload.expires_at ? { expires_at: payload.expires_at } : {}),
        ...(payload.batch_tag ? { batch_tag: payload.batch_tag } : {}),
        skip_duplicates: payload.skip_duplicates ?? true,
        ...(payload.dry_run ? { dry_run: true } : {}),
      },
    }).then(normalizeInventoryImport),
  previewProductStockImport: (productId: number, lines: string[]) =>
    api<Record<string, unknown>>(`/products/${productId}/stock`, {
      method: 'POST',
      body: {
        lines,
        skip_duplicates: true,
        dry_run: true,
      },
    }).then(normalizeStockDryRun),
  dedupProductStock: (productId: number) =>
    api<Record<string, unknown>>(`/products/${productId}/stock/dedup`, {
      method: 'POST',
      body: {},
    }).then(
      (r): StockDedupResponse => ({
        ok: true,
        removed: Number(r.removed ?? r.deleted ?? 0),
        available_count: Number(r.available_count ?? r.available ?? 0),
      })
    ),
  purgeProductStock: (productId: number, body: StockPurgePayload) =>
    api<Record<string, unknown>>(`/products/${productId}/stock/purge`, {
      method: 'POST',
      body,
    }).then(
      (r): StockPurgeResponse => ({
        ok: true,
        deleted: Number(r.deleted ?? r.purged ?? r.removed ?? 0),
        available_count:
          r.available_count !== undefined || r.available !== undefined
            ? Number(r.available_count ?? r.available ?? 0)
            : undefined,
      })
    ),
  exportProductStock: async (
    productId: number,
    params: { status?: string; format?: 'txt' | 'csv' } = {}
  ): Promise<{ filename: string }> => {
    const status = params.status || 'available'
    const format = params.format || 'txt'
    const res = await fetch(
      `/api/products/${productId}/stock/export${buildQuery({ status, format })}`,
      {
        method: 'GET',
        credentials: 'same-origin',
        headers: csrfToken ? { 'X-CSRF-Token': csrfToken } : {},
      }
    )
    if (!res.ok) {
      if (res.status === 401) {
        window.dispatchEvent(new Event('unauthorized'))
      }
      const errPayload = await res.json().catch(() => null)
      throw new Error(formatErrorPayload(errPayload, res.status))
    }
    const blob = await res.blob()
    const disp = res.headers.get('Content-Disposition') || ''
    const match = /filename\*?=(?:UTF-8''|")?([^\s";]+)/i.exec(disp)
    const filename = match?.[1]
      ? decodeURIComponent(match[1].replace(/^"+|"+$/g, ''))
      : `stock-product-${productId}-${status}.${format}`
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = filename
    document.body.appendChild(a)
    a.click()
    document.body.removeChild(a)
    URL.revokeObjectURL(url)
    return { filename }
  },
  deleteInventoryItem: (id: number) =>
    api<{ ok: boolean }>(`/inventory/${id}`, { method: 'DELETE' }),

  // Multi-Spec SKU Mappings
  listSpecMappings: (
    filters: {
      account_id?: number
      platform_item_id?: string
      product_id?: number
      enabled?: boolean
    } = {}
  ) =>
    api<SpecMapping[] | { items: SpecMapping[] }>(
      `/spec-mappings${buildQuery(filters)}`
    ).then((res) => (Array.isArray(res) ? res : (res?.items ?? []))),
  createSpecMapping: (body: SpecMappingInput) =>
    api<SpecMapping>('/spec-mappings', { method: 'POST', body }),
  updateSpecMapping: (id: number, body: Partial<SpecMappingInput>) =>
    api<SpecMapping>(`/spec-mappings/${id}`, { method: 'PUT', body }),
  deleteSpecMapping: (id: number) =>
    api<{ ok: boolean }>(`/spec-mappings/${id}`, { method: 'DELETE' }),

  // Orders, Messages & Auto-Reply Rules
  listOrders: (filters: {
    account_id?: number
    status?: string
    channel?: string
    q?: string
    sort?: 'abnormal_first' | 'newest' | string
    limit?: number
  } = {}) => api<OrderRecord[]>(`/orders${buildQuery({ limit: 100, ...filters })}`),
  getOrdersSummary: (filters: { account_id?: number; channel?: string } = {}) =>
    api<OrdersSummaryResponse>(`/orders/summary${buildQuery(filters)}`),
  getOrderLogs: (id: number) =>
    api<OrderLogsResponse | OrderOperationLogEntry[]>(`/orders/${id}/logs`).then(
      (res): OrderLogsResponse =>
        Array.isArray(res)
          ? { order_id: id, order_no: '', logs: res }
          : {
              order_id: Number(res.order_id ?? id),
              order_no: String(res.order_no ?? ''),
              logs: Array.isArray(res.logs) ? res.logs : [],
            }
    ),
  releaseOrderStock: (id: number) =>
    api<OrderReleaseStockResponse>(`/orders/${id}/release-stock`, {
      method: 'POST',
      body: {},
    }),
  syncOrders: (account_id?: number) =>
    api<OrderSyncResponse>('/orders/sync', {
      method: 'POST',
      body: account_id ? { account_id } : {},
    }),
  refreshOrder: (id: number) =>
    api<{
      ok: boolean
      status: string
      raw?: {
        status_text?: string
        is_completed?: boolean
        refund_time?: string
        closed_time?: string
        completed_time?: string
      }
    }>(`/orders/${id}/refresh`, {
      method: 'POST',
      body: {},
    }),
  syncOrdersCost: (body: { supplier_id?: number; fx_rate?: number } = {}) =>
    api<SyncOrdersCostResponse>('/orders/sync-cost', {
      method: 'POST',
      body,
    }),
  updateOrderCost: (id: number, body: OrderCostUpdatePayload) =>
    api<OrderCostUpdateResponse>(`/orders/${id}/cost`, {
      method: 'PATCH',
      body,
    }),
  fulfillOrder: (id: number, options: { dry_run?: boolean; force_retry?: boolean } = {}) =>
    api<OrderActionResponse>(`/orders/${id}/fulfill`, {
      method: 'POST',
      body: options,
    }),
  shipOrder: (id: number, dry_run = false) =>
    api<OrderActionResponse>(`/orders/${id}/ship`, {
      method: 'POST',
      body: { dry_run },
    }),
  rateOrder: (id: number, content?: string) =>
    api<{ ok: boolean; message: string }>(`/orders/${id}/rate`, {
      method: 'POST',
      body: content !== undefined ? { content } : {},
    }),
  adjustOrderPrice: (id: number, price_cny: number, transport_fee_cny = 0) =>
    api<{ ok: boolean; amount: number; message: string }>(`/orders/${id}/adjust-price`, {
      method: 'POST',
      body: { price_cny, transport_fee_cny },
    }),
  requireOrderFlower: (id: number) =>
    api<{ ok: boolean; message: string }>(`/orders/${id}/flower`, {
      method: 'POST',
      body: {},
    }),
  testAccountProxy: (id: number, proxy_url?: string) =>
    api<{ ok: boolean; latency_ms: number; status_code: number; message: string }>(
      `/accounts/${id}/test-proxy`,
      { method: 'POST', body: proxy_url ? { proxy_url } : {} }
    ),
  getExtAgentConfig: () =>
    api<{
      enabled: boolean
      protocol: 'webhook_v1' | 'dify' | 'fastgpt'
      base_url: string
      has_api_key: boolean
      timeout_sec: number
      pass_order_stage: boolean
    }>('/ext-agent/config'),
  putExtAgentConfig: (body: {
    enabled?: boolean
    protocol?: 'webhook_v1' | 'dify' | 'fastgpt'
    base_url?: string
    api_key?: string
    timeout_sec?: number
    pass_order_stage?: boolean
  }) => api<{
    enabled: boolean
    protocol: 'webhook_v1' | 'dify' | 'fastgpt'
    base_url: string
    has_api_key: boolean
    timeout_sec: number
    pass_order_stage: boolean
  }>('/ext-agent/config', { method: 'PUT', body }),
  testExtAgent: (body: { protocol?: string; base_url?: string; api_key?: string; text?: string }) =>
    api<{ ok: boolean; handled?: boolean; reply_text?: string; duration_ms: number; message: string }>(
      '/settings/test-ext-agent',
      { method: 'POST', body }
    ),
  updateConversationNote: (id: number | string, buyer_note: string) =>
    api<{ ok: boolean; buyer_note: string }>(
      `/chat/conversations/${encodeURIComponent(String(id))}/note`,
      { method: 'PATCH', body: { buyer_note } }
    ),
  getQuickReplies: () =>
    api<{ items: Array<{ id: string; title: string; content: string }> }>('/chat/quick-replies'),
  putQuickReplies: (items: Array<{ id: string; title: string; content: string }>) =>
    api<{ ok: boolean; items: Array<{ id: string; title: string; content: string }> }>(
      '/chat/quick-replies',
      { method: 'PUT', body: { items } }
    ),
  bulkImportListings: (body: { csv_text: string; account_id?: number; save_as_preset?: boolean }) =>
    api<{
      ok: boolean
      created: number
      blocked: number
      total: number
      message: string
      results: Array<{
        row: number
        ok: boolean
        title?: string
        listing_id?: number
        compliance_verdict?: string
        error?: string
      }>
    }>('/listings/bulk-import', { method: 'POST', body, timeoutMs: LONG_API_TIMEOUT_MS }),
  nudgeOrder: (id: number, body: OrderNudgeRequest = {}) =>
    api<OrderNudgeResponse>(`/orders/${id}/nudge`, {
      method: 'POST',
      body,
    }),
  getOrderEvidencePack: (id: number) =>
    api<EvidencePack>(`/orders/${id}/evidence-pack`),
  listMessages: (filters: { account_id?: number; conversation_id?: string; limit?: number } = {}) =>
    api<ChatMessageRecord[]>(`/messages${buildQuery({ limit: 200, ...filters })}`),
  sendMessage: (body: {
    account_id: number
    conversation_id: string
    receiver_id: string
    content: string
    dry_run?: boolean
  }) =>
    api<{ ok: boolean; dry_run: boolean; message: string }>('/messages/send', {
      method: 'POST',
      body,
    }),
  listRules: () => api<AutoReplyRule[]>('/rules'),
  createRule: (body: AutoReplyRuleInput) =>
    api<AutoReplyRule>('/rules', { method: 'POST', body }),
  patchRule: (id: number, body: Partial<AutoReplyRuleInput>) =>
    api<AutoReplyRule>(`/rules/${id}`, { method: 'PATCH', body }),
  deleteRule: (id: number) =>
    api<{ ok: boolean }>(`/rules/${id}`, { method: 'DELETE' }),

  // AI Smart Customer Service & Bargaining Guardrails
  getAiCsConfig: () =>
    api<Record<string, unknown>>('/ai-cs/config').then(normalizeAiCsConfig),
  updateAiCsConfig: (body: AiCsConfigPatch) =>
    api<Record<string, unknown>>('/ai-cs/config', {
      method: 'PUT',
      body,
    }).then(normalizeAiCsConfig),
  testAiCs: (body: AiCsTestPayload) =>
    api<Record<string, unknown>>('/ai-cs/test', {
      method: 'POST',
      body,
    }).then(
      (r): AiCsTestResponse => ({
        ok: r.ok !== undefined ? Boolean(r.ok) : true,
        reply: String(r.reply ?? ''),
        intent: String(r.intent ?? 'general'),
        floor_price: Number(r.floor_price ?? 0),
        triggered_guardrail:
          typeof r.triggered_guardrail === 'string'
            ? r.triggered_guardrail
            : Boolean(r.triggered_guardrail),
        guardrail_reason:
          typeof r.guardrail_reason === 'string'
            ? r.guardrail_reason
            : typeof r.triggered_guardrail === 'string' && r.triggered_guardrail
              ? r.triggered_guardrail
              : undefined,
        buyer_offer:
          typeof r.buyer_offer === 'number' ? r.buyer_offer : null,
        bargaining_allowed:
          r.bargaining_allowed !== undefined
            ? Boolean(r.bargaining_allowed)
            : undefined,
        compliance_sanitized:
          r.compliance_sanitized !== undefined
            ? Boolean(r.compliance_sanitized)
            : undefined,
        llm_used: r.llm_used !== undefined ? Boolean(r.llm_used) : undefined,
        notice: typeof r.notice === 'string' ? r.notice : undefined,
      })
    ),
  setConversationAiPause: (
    conversationId: number,
    body: { paused: boolean; minutes?: number }
  ) =>
    api<ConversationAiPauseResponse>(
      `/chat/conversations/${conversationId}/ai-pause`,
      {
        method: 'POST',
        body,
      }
    ),

  // Chat & History Sync
  openConversation: (payload: OpenConversationPayload) =>
    api<OpenConversationResponse>('/chat/conversations/open', {
      method: 'POST',
      body: payload,
    }),
  transcribeMessage: (messageId: number, force = false) =>
    api<{ ok: boolean; transcript: string; cached?: boolean }>(
      `/chat/messages/${messageId}/transcribe`,
      {
        method: 'POST',
        body: { force },
      }
    ),
  recallMessage: (messageId: number) =>
    api<{ ok: boolean; recalled: boolean; message: string }>(
      `/chat/messages/${messageId}/recall`,
      {
        method: 'POST',
        body: {},
      }
    ),
  startChatSync: (account_id: number | null, mode: 'history' | 'incremental' = 'history') =>
    api<{ ok: boolean; started: number[]; already_running: number[]; states: ChatSyncState[] }>(
      '/chat/sync',
      { method: 'POST', body: { account_id, mode } }
    ),
  chatSyncStatus: (account_id?: number) =>
    api<{ items: ChatSyncState[] }>(`/chat/sync/status${buildQuery({ account_id })}`),
  cancelChatSync: (account_id: number) =>
    api<{ ok: boolean }>('/chat/sync/cancel', { method: 'POST', body: { account_id } }),
  startHistorySync: (
    accountId: number,
    body: { scope?: 'all' | 'items' | 'orders'; mode?: 'full' | 'incremental'; force?: boolean } = {}
  ) =>
    api<HistorySyncState>(`/accounts/${accountId}/sync`, {
      method: 'POST',
      body: { scope: 'all', mode: 'full', ...body },
    }),
  historySyncStatusAll: (account_id?: number) =>
    api<{ items: HistorySyncState[]; running?: boolean }>(`/sync/status${buildQuery({ account_id })}`),

  // -------------------------------------------------------------------------
  // xyhub v2 Multi-Channel Hub, Analytics, Compliance & Watchdog Endpoints
  // -------------------------------------------------------------------------
  getProfitAnalytics: (params: { days?: number; fx?: number } = {}) =>
    api<ProfitAnalytics>(`/analytics/profit${buildQuery(params)}`),

  scanCompliance: (body: { title?: string; description?: string; text?: string }) =>
    api<ComplianceScanResult>('/compliance/scan', { method: 'POST', body }),
  scanComplianceImage: (body: { image_path?: string; image_url?: string }) =>
    api<ImageOCRScanResponse>('/compliance/scan-image', { method: 'POST', body }),
  listComplianceRules: (mode: 'all' | 'rule' | 'whitelist' = 'all') =>
    api<ComplianceRule[]>(`/compliance/rules${buildQuery({ mode })}`),
  upsertComplianceRule: (body: ComplianceRuleUpsertInput) =>
    api<ComplianceRule>('/compliance/rules', { method: 'POST', body }),
  patchComplianceRule: (id: number, body: Partial<ComplianceRuleUpsertInput>) =>
    api<ComplianceRule>(`/compliance/rules/${id}`, { method: 'PATCH', body }),
  deleteComplianceRule: (id: number) =>
    api<{ ok: boolean; id: number }>(`/compliance/rules/${id}`, { method: 'DELETE' }),
  probeComplianceKeyword: (body: { keyword: string; account_id?: number }) =>
    api<KeywordProbeResult>('/compliance/probe-keyword', { method: 'POST', body }),
  getComplianceAuditInsights: (account_id?: number) =>
    api<AuditInsightsResult>(`/compliance/audit-insights${buildQuery({ account_id })}`),

  runWatchdog: (body: { dry_run?: boolean; product_id?: number } = {}) =>
    api<WatchdogStatus>('/watchdog/run', {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  getWatchdogStatus: () => api<WatchdogStatus>('/watchdog/status'),
  applyWatchdogStrategy: (body: WatchdogApplyStrategyRequest) =>
    api<WatchdogApplyStrategyResponse>('/watchdog/apply-strategy', { method: 'POST', body }),

  listChannels: () => api<ChannelConfig[]>('/channels'),
  createChannel: (body: ChannelConfigInput) =>
    api<ChannelConfig>('/channels', { method: 'POST', body }),
  patchChannel: (id: number, body: Partial<ChannelConfigInput>) =>
    api<ChannelConfig>(`/channels/${id}`, { method: 'PATCH', body }),
  deleteChannel: (id: number) =>
    api<{ ok: boolean }>(`/channels/${id}`, { method: 'DELETE' }),
  syncChannel: (id: number, body: { product_ids?: number[] } = {}) =>
    api<ChannelSyncResponse>(`/channels/${id}/sync`, {
      method: 'POST',
      body,
      timeoutMs: LONG_API_TIMEOUT_MS,
    }),
  listChannelSyncLogs: (id: number, limit = 50) =>
    api<ChannelSyncLog[] | { logs?: ChannelSyncLog[]; items?: ChannelSyncLog[] }>(
      `/channels/${id}/sync-logs${buildQuery({ limit })}`
    ).then((res) => (Array.isArray(res) ? res : (res?.logs ?? res?.items ?? []))),

  listRedeemCodes: (filters: {
    product_id?: number
    batch_id?: string
    channel?: string
    status?: string
    limit?: number
  } = {}) => api<RedeemCode[]>(`/redeem-codes${buildQuery(filters)}`),
  createRedeemCodes: (body: RedeemCodeBatchInput) =>
    api<{ ok: boolean; batch_id: string; count: number; codes: RedeemCode[] }>('/redeem-codes', {
      method: 'POST',
      body,
    }),
  revokeRedeemCode: (id: number) =>
    api<{ ok: boolean }>(`/redeem-codes/${id}`, { method: 'DELETE' }),

  redeemPublicCode: (body: { code: string; contact?: string; email?: string }) =>
    api<RedeemResult>('/public/redeem', { method: 'POST', body }),

  // Exposure Insights & Batch Polish
  getExposureInsights: (account_id?: number) =>
    api<ExposureInsightsResponse>(`/exposure/insights${buildQuery({ account_id })}`),
  polishExposureBatch: (body: { item_ids?: string[]; limit?: number } = {}) =>
    api<PolishBatchResponse>('/exposure/polish-batch', { method: 'POST', body }),
  relistExposurePreview: (body: RelistPreviewRequest) =>
    api<RelistPreviewResponse>('/exposure/relist-preview', { method: 'POST', body }),
  relistExposureExecute: (body: RelistExecuteRequest) =>
    api<RelistExecuteResponse>('/exposure/relist-execute', { method: 'POST', body }),

  // CookieCloud Sync
  generateCookieCloudCredentials: () =>
    api<CookieCloudCredentialsResponse>('/cookiecloud/generate-credentials', { method: 'POST' }),
  pullCookieCloud: (body: CookieCloudPullRequest = {}) =>
    api<CookieCloudPullResponse>('/cookiecloud/pull', { method: 'POST', body }),

  // Notification Channels & Logs
  getNotificationChannels: () =>
    api<NotificationChannelsResponse>('/notifications/channels'),
  updateNotificationChannel: (id: string, body: NotificationChannelUpdatePayload) =>
    api<NotificationChannelUpdateResponse>(
      `/notifications/channels/${encodeURIComponent(id)}`,
      { method: 'PUT', body }
    ),
  testNotificationChannel: (
    id: string,
    body: { config?: Record<string, unknown>; message?: string } = {}
  ) =>
    api<TestSingleChannelResponse>(
      `/notifications/channels/${encodeURIComponent(id)}/test`,
      { method: 'POST', body }
    ),
  listNotificationLogs: (limit = 50) =>
    api<NotificationLogEntry[]>(`/notifications/logs${buildQuery({ limit })}`),

  // Phase A Auto-list Flywheel
  getAutopilotOpportunities: (params: { status?: string; category_risk?: string; limit?: number } = {}) =>
    api<AutopilotOpportunitiesResponse>(`/autopilot/opportunities${buildQuery(params)}`),
  runAutopilotScan: () =>
    api<AutopilotScanResponse>('/autopilot/scan', { method: 'POST', body: {} }),
}
