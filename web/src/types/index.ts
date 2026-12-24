// ---------------------------------------------------------------------------
// Core Domain Types (self-contained so legacy src/types.ts can be removed)
// ---------------------------------------------------------------------------

export interface AuthMeResponse {
  authenticated?: boolean
  username: string
  csrf_token: string
  auth_mode?: string
}

export interface LowStockProductSummary {
  id: number
  sku_code?: string
  name: string
  stock_available?: number
  available?: number
  low_stock_alert?: number
  alert?: number
}

export interface AuditLogEntry {
  id?: number
  action: string
  target?: string
  actor?: string
  detail?: string | Record<string, unknown>
  result?: string
  created_at?: string
}

export interface DashboardSupplierSummary {
  id: number
  name: string
  adapter?: string
  enabled?: boolean
  last_status?: string
  last_error?: string | null
  balance?: { amount: number; currency: string; checked_at?: string | null } | null
}

export interface DashboardData {
  automation_enabled: boolean
  accounts: number
  online_accounts: number
  items_online: number
  items_auditing?: number
  items_offline: number
  drafts: number
  orders_total: number
  orders_pending: number
  low_stock_products: LowStockProductSummary[]
  recent_audits: AuditLogEntry[]
  suppliers?: DashboardSupplierSummary[]
}

export interface AppSettings {
  automation_enabled: boolean
  growth_autopilot_enabled?: boolean
  auto_zombie_relist_enabled?: boolean
  polish_heatmap_enabled?: boolean
  growth_daily_edit_cap?: number
  autolist_enabled?: boolean
  autolist_daily_cap?: number
  autolist_online_cap?: number
  autolist_min_profit_cny?: number
  autolist_min_margin_pct?: number
  autolist_probe_after_min?: number
  rules_autoclean_enabled?: boolean
  rules_autogen_enabled?: boolean
  rules_autogen_batch_cap?: number
  rules_autogen_total_cap?: number
  polish_daily_cap?: number
  message_jitter_enabled?: boolean
  fx_rate_usd_cny?: number
  watchdog_interval_sec?: number
  api_token: string
  api_token_set?: boolean
  api_token_masked?: boolean
  mcp_endpoint: string
  ai_base_url: string
  ai_api_key_set: boolean
  ai_model: string
  ai_proxy_url?: string
  image_gen_base_url?: string
  image_gen_api_key_set?: boolean
  image_gen_model?: string
  image_gen_proxy_url?: string
  image_ocr_enabled?: boolean
  image_ocr_base_url?: string
  image_ocr_api_key_set?: boolean
  image_ocr_model?: string
  image_ocr_proxy_url?: string
  autolist_ai_image_fallback_enabled?: boolean
  amap_key_set: boolean
  notify_wecom_bot_id: string
  notify_wecom_secret_set: boolean
  notify_wecom_chat_ids: string[]
  notify_webhook_url: string
  notify_webhook_url_set?: boolean
  notify_events: string[]
  notify_active_count?: number
  notify_active_channels?: string[]
  rate_default_text: string
  polish_hour: number
  polish_hours?: string
  public_base_url?: string
  confirm_nudge_enabled?: boolean
  confirm_nudge_hours?: number
  confirm_nudge_text?: string
  watchdog_oos_strategy?: string
  watchdog_hike_price_cny?: number
  cookiecloud_enabled?: boolean
  cookiecloud_url?: string
  cookiecloud_uuid?: string
  cookiecloud_password_set?: boolean
}

export interface SettingsPatchPayload {
  automation_enabled?: boolean
  growth_autopilot_enabled?: boolean
  auto_zombie_relist_enabled?: boolean
  polish_heatmap_enabled?: boolean
  growth_daily_edit_cap?: number
  autolist_enabled?: boolean
  autolist_daily_cap?: number
  autolist_online_cap?: number
  autolist_min_profit_cny?: number
  autolist_min_margin_pct?: number
  autolist_probe_after_min?: number
  rules_autoclean_enabled?: boolean
  rules_autogen_enabled?: boolean
  rules_autogen_batch_cap?: number
  rules_autogen_total_cap?: number
  polish_daily_cap?: number
  message_jitter_enabled?: boolean
  fx_rate_usd_cny?: number
  watchdog_interval_sec?: number
  regenerate_api_token?: boolean
  ai_base_url?: string
  ai_api_key?: string
  clear_ai_api_key?: boolean
  ai_model?: string
  ai_proxy_url?: string
  image_gen_base_url?: string
  image_gen_api_key?: string
  clear_image_gen_api_key?: boolean
  image_gen_model?: string
  image_gen_proxy_url?: string
  image_ocr_enabled?: boolean
  image_ocr_base_url?: string
  image_ocr_api_key?: string
  clear_image_ocr_api_key?: boolean
  image_ocr_model?: string
  image_ocr_proxy_url?: string
  autolist_ai_image_fallback_enabled?: boolean
  amap_key?: string
  notify_wecom_bot_id?: string
  notify_wecom_secret?: string
  notify_wecom_chat_ids?: string[]
  notify_webhook_url?: string
  notify_events?: string[]
  rate_default_text?: string
  polish_hour?: number
  polish_hours?: string
  public_base_url?: string
  confirm_nudge_enabled?: boolean
  confirm_nudge_hours?: number
  confirm_nudge_text?: string
  watchdog_oos_strategy?: string
  watchdog_hike_price_cny?: number
  cookiecloud_enabled?: boolean
  cookiecloud_url?: string
  cookiecloud_uuid?: string
  cookiecloud_password?: string
  clear_cookiecloud_password?: boolean
}

export interface AiTestRequest {
  ai_base_url?: string
  ai_api_key?: string
  ai_model?: string
  ai_proxy_url?: string
}

export interface AiTestResponse {
  ok: boolean
  model?: string
  base_url?: string
  reply?: string
  latency_ms?: number
  message?: string
}

export interface AiModelInfo {
  id: string
  display_name?: string
  owned_by?: string
  description?: string
}

export interface AiModelsRequest {
  purpose?: 'image_gen'
  ai_base_url?: string
  ai_api_key?: string
  ai_proxy_url?: string
}

export interface AiModelsResponse {
  ok: boolean
  base_url?: string
  models: AiModelInfo[]
  count: number
  latency_ms?: number
  message?: string
}

export interface Account {
  id: number
  account_id: string
  nickname: string
  seller_type: string
  enabled: boolean
  ws_connected: boolean
  auto_reply: boolean
  auto_delivery: boolean
  auto_polish: boolean
  auto_rate: boolean
  auto_relist: boolean
  auto_freeship?: boolean
  auto_flower?: boolean
  has_proxy?: boolean
  proxy_url_masked?: string
  cookie_status: string
  last_seen_at: string | null
  last_error: string | null
  last_keepalive_at?: string | null
  keepalive_status?: string
  keepalive_error?: string | null
}

export interface AccountPatchPayload {
  nickname?: string
  enabled?: boolean
  auto_reply?: boolean
  auto_delivery?: boolean
  auto_polish?: boolean
  auto_rate?: boolean
  auto_relist?: boolean
  auto_freeship?: boolean
  auto_flower?: boolean
  proxy_url?: string
}

export interface AccountVerifyResult {
  ok: boolean
  seller_type: string
  cookie_status: string
  message: string
}

export interface QrStartResponse {
  session_id: string
  qr_url: string
  qr_content: string
  app_jump_url?: string
  expires_in: number
}

export interface AccountKeepaliveInfo {
  account_id: number | string
  success: boolean
  cookie_rotated?: boolean
  session_expired?: boolean
  risk_blocked?: boolean
  method?: string
  message: string
  checked_at?: string | null
}

export interface AccountKeepaliveResponse {
  keepalive: AccountKeepaliveInfo
  account: Account
}

export interface BrowserKeeperStatus {
  available: boolean
  browser_bin?: string
  profile_root: string
  active_sessions: number[]
  profiled_accounts: Record<string, string>
  error?: string
}

export interface BrowserRefreshResult {
  success: boolean
  account_id: number
  cookie_rotated: boolean
  cookies_count: number
  logged_in: boolean
  risk_blocked: boolean
  current_url: string
  message: string
  duration_ms: number
}

export interface BrowserRefreshResponse {
  refresh: BrowserRefreshResult
  account: Account
}

export interface BrowserInteractiveState {
  active: boolean
  account_id: number
  viewport_w: number
  viewport_h: number
  current_url: string
  title: string
  logged_in: boolean
  synced: boolean
  account_key?: string
  nickname?: string
  cookies_count: number
  screenshot_b64?: string
  message?: string
  expires_in_sec: number
}

export interface BrowserSessionActionPayload {
  type: 'click' | 'drag' | 'type' | 'key' | 'navigate' | 'reload' | 'sync'
  x?: number
  y?: number
  to_x?: number
  to_y?: number
  text?: string
  key?: string
  url?: string
}

export interface ReloginLinkResponse {
  token: string
  path: string
  url: string
  expires_at: string
}

export interface PublicReloginInfo {
  valid: boolean
  account_db_id?: number
  nickname?: string
  cookie_status?: string
  expires_at?: string
  message?: string
}

export type ExposureDiagnosis =
  | 'exposure_drop'
  | 'hot'
  | 'low_conversion'
  | 'zombie'
  | 'healthy'
  | string

export interface HourlyHeatBucket {
  hour: number
  consults: number
  orders: number
}

export interface ExposureSummary {
  total_online: number
  total_views: number
  total_wants: number
  avg_want_rate: number
  polished_today: number
  unpolished_online: number
  zombie_count: number
  hot_count: number
  low_conv_count: number
  exposure_drop_count?: number
  polish_hours?: string
  polish_daily_cap?: number
  polish_risk_paused?: boolean
  polish_risk_reason?: string
}

export interface ExposureItemInsight {
  item_id: string
  account_id: number
  title: string
  price_cny: number
  exposure_count?: number
  view_count: number
  want_count: number
  delta_exposure_today?: number
  delta_view_today?: number
  consult_count_7d?: number
  order_count_7d?: number
  refund_count_7d?: number
  exposure_drop?: boolean
  exposure_drop_pct?: number
  want_rate: number
  days_online: number
  polished_at?: string | null
  last_core_edit_at?: string | null
  cooldown_days_left?: number
  can_polish_now: boolean
  relist_round?: number
  diagnosis: ExposureDiagnosis
  suggestion: string
  oos_protected?: boolean
  pre_oos_price_cny?: number | null
}

export interface RelistPreviewRequest {
  item_id: string
  custom_title?: string
  custom_description?: string
  new_price_cny?: number
}

export interface RelistPreviewResponse {
  item_id: string
  account_id: number
  product_id?: number | null
  old_title: string
  new_title: string
  old_description: string
  new_description: string
  old_price_cny: number
  new_price_cny: number
  image_count: number
  image_urls: string[]
  used_ai: boolean
  rewrite_source: 'ai' | 'seo_template' | string
  compliance_verdict: 'pass' | 'warn' | 'block' | string
  compliance_warnings: string[]
}

export interface RelistExecuteRequest {
  item_id: string
  title: string
  description: string
  price_cny: number
  refresh_image: boolean
  mode: 'now' | 'schedule_peak'
  peak_hour_cst?: number
}

export interface RelistExecuteResponse {
  success: boolean
  mode: 'now' | 'schedule_peak' | string
  old_item_id: string
  new_item_id?: string | null
  new_item_url?: string | null
  listing_id?: number | null
  scheduled_at?: string | null
  old_unshelved: boolean
  images_refreshed: boolean
  message: string
}

export interface ExposurePlaybook {
  title: string
  tip: string
  impact: string
}

export interface ExposureInsightsResponse {
  summary: ExposureSummary
  items: ExposureItemInsight[]
  playbooks: ExposurePlaybook[]
  hourly_heatmap?: HourlyHeatBucket[]
  recommended_polish_hours?: number[]
  growth_experiments?: {
    running: number
    won: number
    rolled_back: number
    playbooks_active: number
  }
}

export interface PolishBatchResultItem {
  item_id: string
  success: boolean
  message: string
  ret?: string[]
  data?: Record<string, unknown>
}

export interface PolishBatchResponse {
  polished: number
  failed: number
  results: PolishBatchResultItem[]
}

export interface NotificationLogEntry {
  id: number
  event: string
  title: string
  channel: string
  success: boolean
  detail: string
  created_at: string
}

export interface NotificationChannelDTO {
  id: string
  label: string
  category?: string
  free_no_realname?: boolean
  enabled: boolean
  configured: boolean
  config: Record<string, unknown>
}

export interface NotificationChannelsResponse {
  active_count: number
  active_channels: string[]
  active_labels?: string[]
  channels: NotificationChannelDTO[]
}

export interface NotificationChannelUpdatePayload {
  enabled?: boolean
  config?: Record<string, unknown>
  clear_secret?: boolean
}

export interface NotificationChannelUpdateResponse {
  channel: NotificationChannelDTO
  active_count: number
  active_channels: string[]
  active_labels?: string[]
}

export interface TestSingleChannelResponse {
  ok: boolean
  channel: string
  detail: string
  latency_ms: number
}

export interface QrPollResponse {
  status: 'waiting' | 'scanned' | 'confirmed' | 'expired' | 'error' | string
  account_id?: string
  nickname?: string
  saved_account_db_id?: number
  message: string
}

export interface XianyuItem {
  id: number
  item_id: string
  account_id: number
  account_nickname?: string
  product_id: number | null
  product_name?: string | null
  title: string
  description: string
  price_cny: number
  quantity: number
  status: 'online' | 'auditing' | 'offline' | 'sold' | string
  category_id?: string
  image_urls?: string[]
  video_url?: string | null
  want_count?: number
  view_count?: number
  exposure_count?: number
  polished_at?: string | null
  last_core_edit_at?: string | null
  cooldown_days_left?: number
  removed_at?: string | null
  removed_reason?: string
  removed_suspected_violation?: boolean
  synced_at?: string | null
}

export interface ItemSyncResponse {
  ok: boolean
  synced: number
  online: number
  auditing?: number
  offline: number
  sold?: number
  deleted?: number
  removed_items?: Array<{ item_id: string; title: string; prev_status: string }>
  message: string
}

export interface AutomationRun {
  id: number
  run_key?: string
  task_type: string
  account_id: number
  target_id: string
  target_title: string
  status: 'success' | 'failed' | 'skipped' | 'claimed' | string
  message: string
  duration_ms: number
  created_at: string
}

export interface AutomationRunsResponse {
  runs: AutomationRun[]
  summary: {
    total_24h: number
    success_24h: number
    failed_24h: number
    skipped_24h: number
  }
}

export interface ItemEditPayload {
  account_id?: number
  price_cny?: number
  quantity?: number
  title?: string
  description?: string
  dry_run?: boolean
}

export interface ItemEditResponse {
  ok: boolean
  dry_run: boolean
  diff?: Record<string, unknown>
  item?: XianyuItem
  message: string
}

export interface MediaUploadResponse {
  ok: boolean
  path: string
  url: string
  media_type: 'image' | 'video' | string
  filename: string
  size: number
}

export interface XianyuCategory {
  id: string
  name: string
  group: string
}

export interface XianyuAddress {
  name: string
  district: string
  adcode: string
  location: string
  prov: string
  city: string
  area: string
}

export interface AiCopyResponse {
  title: string
  description: string
  tags: string[]
}

export interface MarketPeerItem {
  item_id?: string
  title: string
  price_cny?: number
  price?: number
  want_count?: number
  area?: string
  seller_name?: string
  seller_nick?: string
  item_url?: string
  main_image?: string
  pic_url?: string
}

export interface MarketSearchResponse {
  keyword: string
  count: number
  median_price_cny: number | null
  suggested_price_cny: number | null
  median?: number | null
  suggested?: number | null
  note?: string
  items: MarketPeerItem[]
}

export interface PriceSuggestRequest {
  keyword: string
  product_name?: string
  product_id?: number
  cost_cny?: number | null
  min_profit_cny?: number
  account_id?: number
}

export interface PriceSuggestStats {
  min: number
  p25: number
  median: number
  p75: number
  max: number
}

export interface PriceSuggestResponse {
  keyword: string
  sample_total: number
  sample_used: number
  stats: PriceSuggestStats | null
  suggested_price_cny: number | null
  range_low_cny: number | null
  range_high_cny: number | null
  floor_cny: number | null
  cost_cny: number | null
  profit_at_suggested_cny: number | null
  source: 'ai' | 'rule' | 'none'
  reason: string
  warnings: string[]
  peers: MarketPeerItem[]
  ai_notice?: string
}

export interface PresetStats {
  published_count: number
  online_item_ids: string[]
  last_published_at?: string | null
}

export interface ListingDraft {
  id: number
  account_id: number
  product_id: number | null
  title: string
  description: string
  price_cny?: number
  price?: number
  quantity?: number
  category_id?: string
  category_name?: string
  address?: Partial<XianyuAddress> & Record<string, unknown>
  image_paths?: string[]
  video_path?: string | null
  status: 'preset' | 'draft' | 'approved' | 'publishing' | 'published' | 'needs_check' | 'failed' | string
  is_preset?: boolean
  source_listing_id?: number | null
  preset_stats?: PresetStats | null
  platform_item_id?: string | null
  last_error?: string | null
  created_at?: string
  updated_at?: string
}

export interface ListingInputPayload {
  account_id: number
  product_id?: number | null
  title: string
  description: string
  price_cny: number
  quantity?: number
  category_id: string
  address: Record<string, unknown>
  image_paths: string[]
  video_path?: string | null
  is_preset?: boolean
}

export interface ListingPublishResponse {
  ok: boolean
  dry_run: boolean
  status: string
  platform_item_id?: string | null
  effective_quantity?: number
  quantity_adjusted?: boolean
  preview?: Record<string, unknown>
  message: string
}

export interface PresetPublishResponse {
  ok: boolean
  dry_run: boolean
  preset_id: number
  account_id?: number
  listing_id?: number
  status?: string
  platform_item_id?: string | null
  effective_quantity?: number
  quantity_adjusted?: boolean
  preview?: Record<string, unknown>
  warnings?: string[]
  duplicate_online_item_ids?: string[]
  blocking?: string[]
  message: string
}

export type DeliveryMode = 'text' | 'stock' | 'webhook' | 'supplier'

export interface DeliveryProduct {
  id: number
  sku_code: string
  name: string
  default_price_cny: number
  delivery_mode: DeliveryMode
  delivery_method?: string
  delivery_template: string
  title_keywords: string[]
  webhook_url: string
  webhook_method: string
  webhook_headers: Record<string, string>
  webhook_body_template: string
  webhook_response_field: string
  webhook_timeout_sec: number
  low_stock_alert: number
  low_stock_threshold?: number
  /** @deprecated 不再使用，AI 底价=进价+最低净利 */
  min_price_cny?: number
  auto_relist: boolean
  active: boolean
  stock_available: number
  stock_locked?: number
  stock_used: number
  stock_expired?: number
  supplier_id?: number | null
  upstream_sku?: string
  supplier_params?: Record<string, unknown>
  margin_guard?: boolean
  min_profit_cny?: number
  max_cost_cny?: number | null
  supplier_name?: string | null
  supplier_adapter?: string | null
  warranty_type?: string
  auto_downshelf_on_oos?: boolean
  oos_strategy?: string
  oos_hike_price_cny?: number
  upstream_stock?: number | null
  upstream_cost_cny?: number | null
  upstream_checked_at?: string | null
  upstream_gone_streak?: number
  upstream_gone_since?: string | null
  archived_at?: string | null
  auto_reprice_cny?: number
  rate_gift_enabled?: boolean
  rate_gift_content?: string
  rate_gift_buyer_daily_once?: boolean
  listing_online_count?: number
  listing_total_count?: number
  listing_min_price_cny?: number | null
  listing_max_price_cny?: number | null
}

export interface ProductPriceSyncItemResult {
  item_id: string
  title: string
  status: 'updated' | 'skipped' | 'failed'
  message?: string
}

export interface ProductPriceSyncResponse {
  ok: boolean
  price_cny: number
  updated: number
  skipped: number
  failed: number
  results: ProductPriceSyncItemResult[]
}

export interface DeliveryProductInput {
  sku_code: string
  name: string
  default_price_cny?: number
  delivery_mode: DeliveryMode
  delivery_method?: string
  delivery_template?: string
  title_keywords?: string[]
  webhook_url?: string
  webhook_method?: string
  webhook_headers?: Record<string, string>
  webhook_body_template?: string
  webhook_response_field?: string
  webhook_timeout_sec?: number
  low_stock_alert?: number
  low_stock_threshold?: number
  auto_relist?: boolean
  active?: boolean
  supplier_id?: number | null
  upstream_sku?: string
  supplier_params?: Record<string, unknown>
  margin_guard?: boolean
  min_profit_cny?: number
  max_cost_cny?: number | null
  warranty_type?: string
  auto_downshelf_on_oos?: boolean
  oos_strategy?: string
  oos_hike_price_cny?: number
  auto_reprice_cny?: number
  rate_gift_enabled?: boolean
  rate_gift_content?: string
  rate_gift_buyer_daily_once?: boolean
}

export interface ProductSupplierBinding {
  id: number
  product_id: number
  supplier_id: number
  upstream_sku: string
  supplier_params?: Record<string, unknown>
  priority: number
  warranty_tier: string
  delivery_method: string
  enabled: boolean
  verified: boolean
  last_cost_cny?: number | null
  last_stock?: number | null
  last_checked_at?: string | null
  last_error?: string
  supplier_name?: string
  supplier_adapter?: string
  supplier_enabled?: boolean
  last_balance?: number | null
  balance_currency?: string
  created_at?: string
  updated_at?: string
}

export interface ProductSupplierBindingInput {
  supplier_id: number
  upstream_sku: string
  priority?: number
  warranty_tier?: string
  delivery_method?: string
  enabled?: boolean
  verified?: boolean
  supplier_params?: Record<string, unknown>
}

export interface ProductSupplierBindingVerifyResponse {
  ok: boolean
  binding?: ProductSupplierBinding | null
  upstream?: Record<string, unknown> | null
  compatibility_warnings?: string[]
  error?: string
}

export interface InventoryItemRecord {
  id: number
  product_id: number
  content_masked: string
  content?: string
  consumed: boolean
  expired?: boolean
  status?: 'available' | 'locked' | 'consumed' | 'expired' | string
  batch_tag?: string
  expires_at?: string | null
  order_id?: number | null
  consumed_order_id?: number | null
  order_no?: string | null
  locked_order_id?: number | null
  locked_order_no?: string | null
  locked_sku_key?: string | null
  locked_at?: string | null
  lock_expires_at?: string | null
  created_at?: string
  consumed_at?: string | null
}

export interface InventoryListResponse {
  counts: Record<string, number>
  items: InventoryItemRecord[]
}

export interface InventoryImportResponse {
  added: number
  imported?: number
  skipped_duplicates: number
  available: number
  available_count?: number
  dry_run?: boolean
  total_lines?: number
  intra_duplicates?: number
  existing_available_conflicts?: number
  existing_locked_conflicts?: number
  existing_consumed_conflicts?: number
  existing_conflicts?: number
  net_importable?: number
}

export interface StockImportDryRunResponse {
  dry_run: boolean
  total_lines: number
  intra_duplicates: number
  existing_available_conflicts: number
  existing_locked_conflicts: number
  existing_consumed_conflicts: number
  existing_conflicts: number
  net_importable: number
  available: number
}

export interface StockImportPayload {
  lines: string[]
  expires_at?: string | null
  batch_tag?: string
  skip_duplicates?: boolean
  dry_run?: boolean
}

export interface StockDedupResponse {
  ok?: boolean
  removed: number
  available_count: number
}

export interface StockPurgePayload {
  scope?: 'expired' | 'available'
  ids?: number[]
}

export interface StockPurgeResponse {
  ok?: boolean
  deleted: number
  available_count?: number
}

export type OrderErrorCategory =
  | 'AUTH_EXPIRED'
  | 'RISK_RGV587'
  | 'RULE_UNBOUND'
  | 'STOCK_INSUFFICIENT'
  | 'SUPPLIER_TIMEOUT'
  | 'SUPPLIER_COST_INVERTED'
  | 'IM_DISCONNECTED'
  | 'IM_SEND_REJECTED'
  | 'CONSIGN_STATUS_MISMATCH'
  | 'DB_CONTENTION'
  | 'INTERNAL_ERR'
  | string

export type OrderStockLockState = 'none' | 'locked' | 'consumed' | string

export interface OrderRecord {
  id: number
  order_no: string
  account_id: number
  product_id: number | null
  channel?: string
  platform_item_id?: string
  buyer_id: string
  buyer_nick?: string
  conversation_id: string
  item_title: string
  sku_spec?: string
  sku_key?: string | null
  quantity: number
  amount_cny?: number
  amount?: number
  status: string
  order_created_at?: string | null
  paid_at?: string | null
  shipped_at?: string | null
  completed_at?: string | null
  nudge_sent_at?: string | null
  rated_at?: string | null
  item_image?: string | null
  fulfillment_status: string
  fulfillment_mode?: string | null
  fulfillment_error?: string | null
  delivered_preview?: string | null
  cost_cny?: number | null
  supplier_id?: number | null
  upstream_order_id?: string | null
  msg_sent?: boolean | number | null
  ship_confirmed?: boolean | number | null
  stock_lock_state?: OrderStockLockState | null
  error_category?: OrderErrorCategory | null
  error_code?: string | null
  retryable?: boolean | number | null
  failed_stage?: string | null
  retry_count?: number | null
  last_error_at?: string | null
  is_history?: boolean | number | null
}

export interface OrderOperationLogEntry {
  id: number
  order_id?: number | null
  order_no: string
  sku_key: string
  event_type: string
  stage: string
  actor: string
  status: 'ok' | 'warn' | 'error' | string
  error_category?: string
  error_code?: string
  duration_ms: number
  summary: string
  metadata_json?: string
  created_at: string
}

export interface OrderLogsResponse {
  order_id: number
  order_no: string
  logs: OrderOperationLogEntry[]
}

export interface OrderReleaseStockResponse {
  ok: boolean
  released: number
  message: string
}

export interface OrdersSummaryResponse {
  all: number
  pending_pay: number
  paid: number
  shipped: number
  pending_rate: number
  completed: number
  refunded: number
  closed: number
  abnormal: number
  failed: number
  delivery_pending: number
  [key: string]: number | undefined
}

export interface OrderCostUpdatePayload {
  cost?: number
  currency?: 'USD' | 'CNY' | string
  cost_cny?: number
  fx_rate?: number
  supplier_id?: number
  upstream_order_id?: string
}

export interface OrderCostUpdateResponse {
  ok: boolean
  order_id: number
  cost: number
  currency: string
  fx_rate: number
  cost_cny: number
}

export interface SyncOrdersCostResponse {
  ok: boolean
  orders_reconciled: number
  products_updated: number
  message: string
  results?: Array<Record<string, unknown>>
}

export interface OrderSyncResponse {
  ok: boolean
  synced: number
  auto_fulfilled: number
  message: string
}

export interface OrderActionResponse {
  ok: boolean
  dry_run: boolean
  status?: string
  preview?: Record<string, unknown>
  message: string
}

export interface OrderNudgeRequest {
  dry_run?: boolean
  custom_text?: string
}

export interface OrderNudgeResponse {
  order_id: number
  order_no: string
  dry_run: boolean
  sent: boolean
  message: string
  nudge_text: string
}

export interface CookieCloudCredentialsResponse {
  uuid: string
  password: string
  push_server_url: string
}

export interface CookieCloudPullRequest {
  url?: string
  uuid?: string
  password?: string
}

export interface CookieCloudPullResponse {
  success: boolean
  account_db_id: number
  account_id: string
  nickname: string
  cookies_merged: number
  has_x5sec: boolean
  domains_found: string[]
  source: string
  message: string
}

export interface ChatMessagePayload {
  urls?: string[]
  audio_url?: string
  duration?: number
  transcript?: string
  title?: string
  desc?: string
  url?: string
  order_no?: string
  snapshot?: string
  width?: number
  height?: number
  recalled?: boolean
  recalled_at?: string
  recalled_by?: string
  recalled_direction?: 'in' | 'out' | string
  origin_text?: string
  peer_read?: boolean
  peer_read_at?: string
  self_read?: boolean
}

export interface ChatMessageRecord {
  id: number
  account_id: number
  conversation_id: string
  sender_id: string
  content: string
  direction: 'in' | 'out' | string
  handled: boolean
  created_at: string
}

export interface OpenConversationPayload {
  account_id: number
  conversation_id?: string
  buyer_id?: string
  item_id?: string
  order_no?: string
}

export interface OpenConversationResponse {
  id?: number
  account_id: number
  conversation_id: string
  buyer_id?: string
  buyer_nick?: string
  buyer_avatar?: string
  item_id?: string
  item_title?: string
  item_image?: string
  order_no?: string
  created?: boolean
  message?: string
}

export interface AutoReplyRule {
  id: number
  name: string
  keyword: string
  match_type: 'contains' | 'exact' | 'regex'
  rule_type?: 'keyword' | 'first_consult' | 'default_fallback'
  item_id?: string
  item_ids?: string[]
  reply_text: string
  reply_once?: boolean
  handoff_notify?: boolean
  account_id: number | null
  enabled: boolean
}

export interface AutoReplyRuleInput {
  name: string
  keyword: string
  match_type: 'contains' | 'exact' | 'regex'
  rule_type?: 'keyword' | 'first_consult' | 'default_fallback'
  item_id?: string
  item_ids?: string[]
  reply_text: string
  reply_once?: boolean
  handoff_notify?: boolean
  account_id: number | null
  enabled: boolean
}

export interface AiCsConfig {
  ai_enabled?: boolean
  ai_api_key_set?: boolean
  ai_base_url?: string
  ai_api_key?: string
  ai_model?: string
  ai_proxy_url?: string
  ai_cs_enabled: boolean
  ai_cs_system_prompt: string
  default_system_prompt?: string
  ai_cs_bargain_enabled: boolean
  ai_cs_takeover_pause_minutes: number
}

export interface AiCsConfigPatch {
  ai_base_url?: string
  ai_api_key?: string
  clear_ai_api_key?: boolean
  ai_model?: string
  ai_proxy_url?: string
  ai_cs_enabled?: boolean
  ai_cs_system_prompt?: string
  ai_cs_bargain_enabled?: boolean
  ai_cs_takeover_pause_minutes?: number
}

export interface AiCsTestPayload {
  message: string
  item_title?: string
  item_price?: number
  min_profit_cny?: number
  upstream_cost_cny?: number
  bargain_enabled?: boolean
  history?: Array<{ role: 'user' | 'assistant'; content: string }>
}

export interface AiCsTestResponse {
  ok?: boolean
  reply: string
  intent: string
  floor_price: number
  triggered_guardrail: boolean | string
  guardrail_reason?: string
  buyer_offer?: number | null
  bargaining_allowed?: boolean
  compliance_sanitized?: boolean
  llm_used?: boolean
  notice?: string
}

export interface ConversationAiPauseResponse {
  ok?: boolean
  paused?: boolean
  ai_paused_until: string | null
}

export interface SpecMapping {
  id: number
  account_id: number
  account_nickname?: string
  platform_item_id: string
  item_title?: string
  spec_keyword: string
  product_id: number
  product_name?: string
  sku_code?: string
  priority: number
  enabled: boolean
  created_at?: string
}

export interface SpecMappingInput {
  account_id?: number
  platform_item_id?: string
  spec_keyword: string
  product_id: number
  priority?: number
  enabled?: boolean
}

// ---------------------------------------------------------------------------
// Extended Multi-Channel Hub & Optimization Types (xyhub v2)
// ---------------------------------------------------------------------------

export type ChannelKind = 'sellauth' | 'digiseller' | 'inbound' | string

export interface ChannelConfig {
  id: number
  code: string
  name: string
  kind: ChannelKind
  enabled: boolean
  has_secret?: boolean
  has_api_key?: boolean
  config: Record<string, unknown>
  fee_rate: number
  fee_cap_cny: number | null
  webhook_url?: string
  last_sync_at?: string | null
  last_sync_status?: 'ok' | 'partial' | 'error' | 'skipped' | string
  last_sync_error?: string
  created_at?: string
  updated_at?: string
}

export interface ChannelSyncLog {
  id: number
  channel_id: number
  channel_code: string
  product_id?: number | null
  sku_code: string
  external_item_id: string
  reason: string
  status: 'ok' | 'error' | 'skipped' | string
  detail: string
  duration_ms: number
  created_at: string
}

export interface ChannelSyncSummary {
  channel_id: number
  channel_code: string
  kind: string
  status: 'ok' | 'partial' | 'error' | 'skipped' | string
  synced_count: number
  failed_count: number
  skipped_count: number
  last_error?: string
  duration_ms: number
}

export interface ChannelSyncResponse {
  ok: boolean
  reason?: string
  channels?: ChannelSyncSummary[]
  synced: number
  failed: number
  skipped: number
}

export interface ChannelConfigInput {
  code: string
  name: string
  kind: ChannelKind
  enabled?: boolean
  secret?: string
  api_key?: string
  config?: Record<string, unknown>
  fee_rate?: number
  fee_cap_cny?: number | null
}

export type RedeemCodeStatus = 'unused' | 'redeemed' | 'revoked' | string

export interface RedeemCode {
  id: number
  code: string
  product_id: number
  product_name?: string
  batch_id: string
  channel: string
  price_cny: number
  status: RedeemCodeStatus
  order_id?: number | null
  delivered_content?: string | null
  redeemed_at?: string | null
  redeemed_ip?: string | null
  expires_at?: string | null
  created_at?: string
}

export interface RedeemCodeBatchInput {
  product_id: number
  count: number
  channel?: string
  price_cny?: number
  prefix?: string
  expires_in_days?: number | null
}

export interface RedeemResult {
  ok: boolean
  code: string
  status: RedeemCodeStatus
  product_name?: string
  delivered_content?: string
  redeemed_at?: string | null
  warranty_notice?: string
  message?: string
  error?: string
}

export type ComplianceSeverity = 'block' | 'warn' | 'info' | string
export type ComplianceEvidenceSource =
  | 'official_rule'
  | 'search_verified'
  | 'audit_learned'
  | 'custom'
  | string

export interface ComplianceHit {
  word: string
  term?: string
  matched_text?: string
  replacement?: string
  reason?: string
  evidence_source?: ComplianceEvidenceSource
  category: string
  severity: ComplianceSeverity
  field?: string
  suggestion?: string
  positions?: number[]
}

export interface ComplianceScanResult {
  ok: boolean
  safe: boolean
  passed?: boolean
  verdict?: string
  risk_level: 'low' | 'medium' | 'high' | string
  score: number
  hits: ComplianceHit[]
  sanitized_title?: string
  sanitized_description?: string
  warnings?: string[]
  suggestions?: string[]
}

export interface ComplianceRule {
  id: number
  term: string
  mode: 'rule' | 'whitelist' | string
  category: string
  severity: 'high' | 'medium' | 'low' | string
  penalty: number
  replacement: string
  reason: string
  evidence_source: ComplianceEvidenceSource
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface ComplianceRuleUpsertInput {
  term: string
  mode?: 'rule' | 'whitelist'
  category?: string
  severity?: 'high' | 'medium' | 'low'
  penalty?: number
  replacement?: string
  reason?: string
  evidence_source?: ComplianceEvidenceSource
  enabled?: boolean
}

export interface KeywordProbeResult {
  keyword: string
  verdict: 'visible' | 'blocked' | 'shadow_filtered' | string
  count: number
  book_noise_count: number
  median_price_cny: number | null
  sample_titles: string[]
  already_in_rules: boolean
  message: string
}

export interface AuditingItemDiagnosis {
  item_id: string
  account_id: number
  title: string
  status: string
  score: number
  verdict: string
  hits: ComplianceHit[]
}

export interface AuditCandidateTerm {
  term: string
  auditing_count: number
  online_count: number
  sample_titles: string[]
}

export interface AuditInsightsResult {
  online_count: number
  auditing_count: number
  offline_count: number
  diagnosed_items: AuditingItemDiagnosis[]
  candidate_terms: AuditCandidateTerm[]
}

export interface ImageOCRScanResponse {
  passed: boolean
  skipped?: boolean
  config_missing?: boolean
  verdict: 'pass' | 'block' | string
  reason?: string
  extracted_text?: string
  has_qr_code: boolean
  has_contact_info: boolean
  has_external_url: boolean
  has_watermark: boolean
  risk_notes?: string
  compliance_hits?: ComplianceHit[]
  warnings?: string[]
}

export interface EvidencePack {
  order_id: number
  order_no: string
  channel?: string
  generated_at: string
  buyer_id: string
  buyer_nick?: string
  item_title: string
  amount_cny: number
  paid_at?: string | null
  shipped_at?: string | null
  fulfillment_status: string
  fulfillment_mode?: string | null
  delivered_content_masked?: string | null
  upstream_order_id?: string | null
  warranty_type?: string
  warranty_statement?: string
  timeline: Array<{
    time: string
    event: string
    detail?: string
  }>
  chat_excerpt: Array<{
    time: string
    direction: 'in' | 'out' | 'system' | string
    sender: string
    content: string
  }>
  markdown_summary: string
}

export interface ChannelProfitRow {
  channel: string
  channel_name?: string
  orders_count: number
  refund_count: number
  gross_revenue_cny: number
  cost_cny: number
  fee_cny: number
  risk_reserve_cny: number
  refund_cny: number
  refund_rate_pct: number
  net_profit_cny: number
  margin_pct: number
}

export interface SkuProfitRow {
  product_id?: number | null
  sku_code: string
  product_name: string
  orders_count: number
  refund_count: number
  gross_revenue_cny: number
  cost_cny: number
  fee_cny: number
  risk_reserve_cny: number
  refund_cny: number
  refund_rate_pct: number
  net_profit_cny: number
  margin_pct: number
  avg_price_cny?: number
  upstream_cost_cny?: number | null
}

export interface ProfitAnalytics {
  period_days: number
  range?: string
  fx_rate?: number
  summary: {
    orders_count: number
    fulfilled_count: number
    refund_count: number
    gross_revenue_cny: number
    total_cost_cny: number
    total_fee_cny: number
    risk_reserve_cny: number
    total_refund_cny: number
    refund_rate_pct: number
    net_profit_cny: number
    margin_pct: number
  }
  by_channel: ChannelProfitRow[]
  by_sku: SkuProfitRow[]
  daily?: Array<{
    date: string
    orders: number
    revenue_cny: number
    cost_cny: number
    profit_cny: number
  }>
}

export interface SupplierAdapterPreset {
  key: string
  label: string
  description: string
  default_base_url: string
  key_label: string
  docs_url: string
  config_example: Record<string, unknown>
}

export interface SupplierTestResponse {
  ok: boolean
  amount?: number | null
  currency?: string
  status_code?: number
  message?: string
  error?: string
  latency_ms?: number
}

export interface SupplierProductDetailResponse {
  sku: string
  name: string
  price?: number
  currency?: string
  price_cny?: number
  cost_cny?: number
  stock?: number | null
  in_stock?: boolean
  delivery_type?: string
  category?: string
  description?: string
  delivery_instructions?: string
  duration?: string
  region?: string
  warranty?: string
  supplier_id: number
  supplier_name: string
  delivery_profile?: Record<string, unknown>
  [key: string]: unknown
}

export interface SupplierReconcileMatch {
  order_id?: number
  order_no?: string
  upstream_order_id?: string
  cost_cny?: number
  [key: string]: unknown
}

export interface SupplierReconcileResponse {
  ok: boolean
  supplier_id: number
  supplier_name: string
  currency: string
  fx_rate: number
  upstream_orders_found: number
  orders_reconciled: number
  products_updated: number
  matched?: SupplierReconcileMatch[]
  warnings?: string[]
}

export interface ProductDeliveryTestResponse {
  ok: boolean
  mode?: string
  dry_run?: boolean
  spent?: boolean
  message?: string
  upstream_sku?: string
  upstream?: Record<string, unknown>
  amount_cny?: number
  cost_cny?: number | null
  margin_cny?: number | null
  min_profit_cny?: number
  balance?: SupplierTestResponse | null
  blocked?: boolean
  blocked_reason?: string
  available?: number
  locked?: number
  expired?: number
  preview?: string
  sample_content?: string
  warnings?: string[]
  error?: string
}

export interface WatchdogProductCheck {
  product_id: number
  sku_code: string
  product_name: string
  supplier_id?: number | null
  supplier_name?: string | null
  upstream_sku?: string
  in_stock: boolean | null
  upstream_stock?: number | null
  upstream_cost_cny?: number | null
  default_price_cny?: number
  margin_cny?: number | null
  alert_reason?: string
  alert_message?: string
  action_taken?: 'none' | 'downshelf' | 'reshelf' | 'alert' | 'price_hike' | 'price_restore' | string
  oos_strategy?: string
  price_protected_count: number
  price_restored_count: number
  relisted_count?: number
  price_followed_count?: number
  follow_price_cny?: number | null
  affected_items?: string[]
  error?: string | null
  checked_at?: string
}

export interface WatchdogStatus {
  enabled: boolean
  running: boolean
  interval_sec?: number
  last_run_at?: string | null
  last_duration_ms?: number | null
  checked_count: number
  oos_count: number
  downshelf_count: number
  relisted?: number
  inversion_count: number
  oos_strategy?: string
  price_protected: number
  price_restored: number
  price_followed?: number
  last_error?: string | null
  results: WatchdogProductCheck[]
}

export interface WatchdogApplyStrategyRequest {
  oos_strategy: 'price_hike' | 'downshelf' | 'alert_only'
  oos_hike_price_cny?: number
}

export interface WatchdogApplyStrategyResponse {
  updated_products: number
  oos_strategy: string
  oos_hike_price_cny: number
}

export interface SupplierBalance {
  amount: number
  currency: string
  checked_at?: string | null
}

export interface SupplierDeliveryProfile {
  has_order_api?: boolean
  order_method?: string
  order_path?: string
  content_path?: string
  content_multi_path?: string
  order_id_path?: string
  idempotency_header?: string
  supports_price_lookup?: boolean
  supports_order_lookup?: boolean
  supports_balance?: boolean
  currency?: string
  fx?: number
  auth_type?: string
}

export interface SupplierRecord {
  id: number
  name: string
  adapter: string
  adapter_label?: string
  base_url: string
  enabled: boolean
  has_key: boolean
  config: Record<string, unknown>
  capabilities?: Partial<Record<'balance' | 'catalog' | 'price_lookup' | 'order_lookup', boolean>>
  delivery_profile?: SupplierDeliveryProfile
  last_status: 'ok' | 'error' | 'unknown' | string
  last_error?: string | null
  balance: SupplierBalance | null
  product_count?: number
  created_at?: string
  updated_at?: string
}

export interface SupplierInput {
  name?: string
  adapter?: string
  base_url?: string
  api_key?: string | null
  clear_api_key?: boolean
  config?: Record<string, unknown>
  enabled?: boolean
}

export interface AutopilotScoreBreakdown {
  profit_score: number
  demand_score: number
  compliance_score: number
  risk_score: number
  total_score: number
  channel_fee_cny: number
  risk_reserve_cny: number
  refund_rate: number
  refund_rate_source: string
  refund_risk_cny: number
  warranty_type: string
  peer_count: number
  peer_want_sum: number
  peer_median_price_cny: number
  compliance_verdict: string
  compliance_warnings: number
  requires_probation: boolean
  hard_gate_failed?: string
}

export interface AutopilotOpportunity {
  id: number
  channel: string
  supplier_id: number
  supplier_name?: string
  upstream_sku: string
  product_id: number | null
  preset_id?: number | null
  title: string
  category_key: string
  category_risk: 'safe' | 'account' | 'edu' | 'unknown' | string
  cost_cny: number
  suggested_price_cny: number
  est_net_profit_cny: number
  est_margin_pct: number
  refund_risk_cny: number
  demand_score: number
  upstream_stock: number | null
  in_stock: boolean
  peer_count: number
  peer_median_price_cny: number | null
  peer_want_sum: number
  compliance_status: string
  score: number
  score_breakdown?: AutopilotScoreBreakdown
  status: 'candidate' | 'listed' | 'rejected' | 'blacklisted' | 'probation' | string
  reject_reason: string
  image_fail_count?: number
  image_fail_reason?: string
  image_next_retry_at?: string | null
  eligibility_reason?: string
  violation_reason?: string
  listed_item_id?: string
  listed_account_id?: number | null
  listed_at?: string | null
  created_at: string
  updated_at: string
}

export interface AutopilotCategoryBlacklist {
  category_key: string
  reason: string
  created_at: string
}

export interface AutopilotSummary {
  autolist_enabled: boolean
  automation_enabled: boolean
  listed_today: number
  remaining_today: number
  daily_cap: number
  online_count: number
  online_cap: number
  min_profit_cny: number
  min_margin_pct: number
  probe_after_min?: number
  rules_autoclean_enabled?: boolean
  rules_autogen_enabled?: boolean
  rules_autogen_batch_cap?: number
  rules_autogen_total_cap?: number
  candidate_count: number
  listed_count: number
  probation_count: number
  rejected_count: number
  blacklisted_count: number
  blacklisted_categories_count: number
  next_scan_at?: string | null
  next_publish_earliest_at?: string | null
  blocked_reasons?: string[]
  paused_reason?: string
}

export interface AutopilotOpportunitiesResponse {
  items: AutopilotOpportunity[]
  summary: AutopilotSummary
  blacklisted_categories: AutopilotCategoryBlacklist[]
}

export interface AutopilotScanResponse {
  ok: boolean
  scanned: number
  candidates: number
  rejected: number
  blacklisted: number
  promoted: number
  rules_created?: number
  presets_created?: number
  warnings?: string[]
  duration_ms: number
}
