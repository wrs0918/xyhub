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
  api_token: string
  mcp_endpoint: string
  ai_base_url: string
  ai_api_key_set: boolean
  ai_model: string
  amap_key_set: boolean
  notify_wecom_bot_id: string
  notify_wecom_secret_set: boolean
  notify_wecom_chat_ids: string[]
  notify_webhook_url: string
  notify_events: string[]
  rate_default_text: string
  polish_hour: number
}

export interface SettingsPatchPayload {
  automation_enabled?: boolean
  regenerate_api_token?: boolean
  ai_base_url?: string
  ai_api_key?: string
  ai_model?: string
  amap_key?: string
  notify_wecom_bot_id?: string
  notify_wecom_secret?: string
  notify_wecom_chat_ids?: string[]
  notify_webhook_url?: string
  notify_events?: string[]
  rate_default_text?: string
  polish_hour?: number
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
  cookie_status: string
  last_seen_at: string | null
  last_error: string | null
}

export interface AccountPatchPayload {
  nickname?: string
  enabled?: boolean
  auto_reply?: boolean
  auto_delivery?: boolean
  auto_polish?: boolean
  auto_rate?: boolean
  auto_relist?: boolean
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
  expires_in: number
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
  polished_at?: string | null
  synced_at?: string | null
}

export interface ItemSyncResponse {
  ok: boolean
  synced: number
  online: number
  auditing?: number
  offline: number
  sold?: number
  message: string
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
  min_price_cny?: number
  auto_relist: boolean
  active: boolean
  stock_available: number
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
  upstream_stock?: number | null
  upstream_cost_cny?: number | null
  upstream_checked_at?: string | null
}

export interface DeliveryProductInput {
  sku_code: string
  name: string
  default_price_cny: number
  delivery_mode: DeliveryMode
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
  min_price_cny?: number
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
}

export interface InventoryItemRecord {
  id: number
  product_id: number
  content_masked: string
  content?: string
  consumed: boolean
  expired?: boolean
  status?: 'available' | 'consumed' | 'expired' | string
  batch_tag?: string
  expires_at?: string | null
  order_id?: number | null
  consumed_order_id?: number | null
  order_no?: string | null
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
}

export interface StockImportPayload {
  lines: string[]
  expires_at?: string | null
  batch_tag?: string
  skip_duplicates?: boolean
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
  quantity: number
  amount_cny?: number
  amount?: number
  status: string
  order_created_at?: string | null
  paid_at?: string | null
  shipped_at?: string | null
  completed_at?: string | null
  rated_at?: string | null
  item_image?: string | null
  fulfillment_status: string
  fulfillment_mode?: string | null
  fulfillment_error?: string | null
  delivered_preview?: string | null
  cost_cny?: number | null
  supplier_id?: number | null
  upstream_order_id?: string | null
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
  reply_text: string
  account_id: number | null
  enabled: boolean
}

export interface AutoReplyRuleInput {
  name: string
  keyword: string
  match_type: 'contains' | 'exact' | 'regex'
  reply_text: string
  account_id: number | null
  enabled: boolean
}

export interface AiCsConfig {
  ai_enabled?: boolean
  ai_api_key_set?: boolean
  ai_base_url?: string
  ai_model?: string
  ai_cs_enabled: boolean
  ai_cs_system_prompt: string
  default_system_prompt?: string
  ai_cs_max_discount_pct: number
  ai_cs_takeover_pause_minutes: number
}

export interface AiCsConfigPatch {
  ai_cs_enabled?: boolean
  ai_cs_system_prompt?: string
  ai_cs_max_discount_pct?: number
  ai_cs_takeover_pause_minutes?: number
}

export interface AiCsTestPayload {
  message: string
  item_title?: string
  item_price?: number
  min_price_cny?: number
  max_discount_pct?: number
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
  created_at?: string
  updated_at?: string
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
  gross_revenue_cny: number
  cost_cny: number
  fee_cny: number
  refund_cny: number
  net_profit_cny: number
  margin_pct: number
}

export interface SkuProfitRow {
  product_id: number | null
  sku_code: string
  product_name: string
  orders_count: number
  gross_revenue_cny: number
  cost_cny: number
  fee_cny: number
  net_profit_cny: number
  margin_pct: number
  avg_price_cny?: number
  upstream_cost_cny?: number | null
}

export interface ProfitAnalytics {
  period_days: number
  from?: string
  to?: string
  summary: {
    orders_count: number
    fulfilled_count: number
    gross_revenue_cny: number
    total_cost_cny: number
    total_fee_cny: number
    total_refund_cny: number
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
  action_taken?: 'none' | 'downshelf' | 'reshelf' | 'alert' | string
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
  inversion_count: number
  last_error?: string | null
  results: WatchdogProductCheck[]
}

export interface SupplierBalance {
  amount: number
  currency: string
  checked_at?: string | null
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
