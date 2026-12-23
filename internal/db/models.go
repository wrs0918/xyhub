package db

import "time"

// Account mirrors the `accounts` table.
type Account struct {
	ID           int64      `json:"id"`
	AccountID    string     `json:"account_id"`
	Nickname     string     `json:"nickname"`
	Cookie       string     `json:"-"`
	SellerType   string     `json:"seller_type"`
	Enabled      bool       `json:"enabled"`
	WSConnected  bool       `json:"ws_connected"`
	Status       string     `json:"status"`
	CookieStatus string     `json:"cookie_status"`
	LastError       string     `json:"last_error"`
	LastSeenAt      *time.Time `json:"last_seen_at"`
	DeviceID        string     `json:"device_id"`
	LastKeepaliveAt *time.Time `json:"last_keepalive_at"`
	KeepaliveStatus string     `json:"keepalive_status"`
	KeepaliveError  string     `json:"keepalive_error"`
	AutoReply       bool       `json:"auto_reply"`
	AutoDelivery bool       `json:"auto_delivery"`
	AutoPolish   bool       `json:"auto_polish"`
	AutoRate     bool       `json:"auto_rate"`
	AutoRelist   bool       `json:"auto_relist"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// Supplier mirrors the `suppliers` table. APIKey is never serialized to JSON.
type Supplier struct {
	ID              int64      `json:"id"`
	Name            string     `json:"name"`
	Adapter         string     `json:"adapter"`
	BaseURL         string     `json:"base_url"`
	APIKey          string     `json:"-"`
	ConfigJSON      string     `json:"config_json"`
	Enabled         bool       `json:"enabled"`
	LastStatus      string     `json:"last_status"`
	LastError       string     `json:"last_error"`
	LastBalance     *float64   `json:"last_balance"`
	BalanceCurrency string     `json:"balance_currency"`
	LastCheckedAt   *time.Time `json:"last_checked_at"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Product mirrors the `products` table (including new warranty & upstream stock columns).
type Product struct {
	ID                   int64      `json:"id"`
	SKUCode              string     `json:"sku_code"`
	Name                 string     `json:"name"`
	Description          string     `json:"description"`
	DefaultPriceCNY      float64    `json:"default_price_cny"`
	DeliveryMode         string     `json:"delivery_mode"` // text | stock | webhook | supplier
	DeliveryMethod       string     `db:"delivery_method" json:"delivery_method"`
	DeliveryTemplate     string     `json:"delivery_template"`
	TitleKeywordsJSON    string     `json:"title_keywords_json"`
	ImagePaths           string     `json:"image_paths"`
	WebhookURL           string     `json:"webhook_url"`
	WebhookMethod        string     `json:"webhook_method"`
	WebhookHeadersJSON   string     `json:"webhook_headers_json"`
	WebhookBodyTemplate  string     `json:"webhook_body_template"`
	WebhookResponseField string     `json:"webhook_response_field"`
	WebhookTimeoutSec    int        `json:"webhook_timeout_sec"`
	SupplierID           *int64     `json:"supplier_id"`
	UpstreamSKU          string     `json:"upstream_sku"`
	SupplierParamsJSON   string     `json:"supplier_params_json"`
	MarginGuard          bool       `json:"margin_guard"`
	MinProfitCNY         float64    `json:"min_profit_cny"`
	MaxCostCNY           *float64   `json:"max_cost_cny"`
	LowStockAlert        int        `json:"low_stock_alert"`
	AutoRelist           bool       `json:"auto_relist"`
	Active               bool       `json:"active"`
	WarrantyType         string     `json:"warranty_type"` // first_login | full_period | none
	AutoDownshelfOnOOS   bool       `json:"auto_downshelf_on_oos"`
	OOSStrategy          string     `json:"oos_strategy"`
	OOSHikePriceCNY      float64    `json:"oos_hike_price_cny"`
	PriceRefCostCNY      *float64   `json:"price_ref_cost_cny"`
	OOSStreak            int        `json:"oos_streak"`
	CostDropGuardPct     float64    `json:"cost_drop_guard_pct"`
	RefundBreakerRate    float64    `json:"refund_breaker_rate"`
	FAQGuide             string     `json:"faq_guide"`
	UpstreamStock        *int       `json:"upstream_stock"`
	UpstreamCostCNY      *float64   `json:"upstream_cost_cny"`
	UpstreamCheckedAt    *time.Time `json:"upstream_checked_at"`
	UpstreamGoneStreak   int        `json:"upstream_gone_streak"`
	UpstreamGoneSince    *time.Time `json:"upstream_gone_since"`
	ArchivedAt           *time.Time `json:"archived_at"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// PlatformItem mirrors the `platform_items` table.
type PlatformItem struct {
	ID             int64      `json:"id"`
	AccountID      int64      `json:"account_id"`
	ProductID      *int64     `json:"product_id"`
	ItemID         string     `json:"item_id"`
	Title          string     `json:"title"`
	Description    string     `json:"description"`
	PriceCNY       float64    `json:"price_cny"`
	Quantity       int        `json:"quantity"`
	Status         string     `json:"status"` // online | offline | sold | deleted
	CategoryID     string     `json:"category_id"`
	ImageURLsJSON  string     `json:"image_urls_json"`
	VideoURL       string     `json:"video_url"`
	WantCount      int        `json:"want_count"`
	ViewCount      int        `json:"view_count"`
	PolishedAt     *time.Time `json:"polished_at"`
	RelistedItemID string     `json:"relisted_item_id"`
	OOSProtected   bool       `json:"oos_protected"`
	PreOOSPriceCNY *float64   `json:"pre_oos_price_cny"`
	OOSProtectedAt *time.Time `json:"oos_protected_at"`
	LastCoreEditAt *time.Time `json:"last_core_edit_at"`
	RelistRound    int        `json:"relist_round"`
	SyncedAt       time.Time  `json:"synced_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// Listing mirrors the `listings` table.
type Listing struct {
	ID              int64      `json:"id"`
	ProductID       *int64     `json:"product_id"`
	AccountID       int64      `json:"account_id"`
	ItemID          string     `json:"item_id"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	Price           float64    `json:"price"`
	Quantity        int        `json:"quantity"`
	CategoryID      string     `json:"category_id"`
	CategoryName    string     `json:"category_name"`
	AddressJSON     string     `json:"address_json"`
	ImagePaths      string     `json:"image_paths"`
	VideoPath       *string    `json:"video_path"`
	ShippingMethod  string     `json:"shipping_method"`
	Status          string     `json:"status"`
	IsPreset        bool       `json:"is_preset"`
	SourceListingID *int64     `json:"source_listing_id"`
	SourceItemID    string     `json:"source_item_id"`
	ScheduledAt     *time.Time `json:"scheduled_at"`
	PublishedAt     *time.Time `json:"published_at"`
	LastError       string     `json:"last_error"`
	Version         int        `json:"version"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// ReplyRule mirrors the `reply_rules` table.
type ReplyRule struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	AccountID *int64    `json:"account_id"`
	ItemID    string    `json:"item_id"`
	Keyword   string    `json:"keyword"`
	MatchType string    `json:"match_type"` // contains | exact | regex
	ReplyText string    `json:"reply_text"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Message mirrors the `messages` table.
type Message struct {
	ID              int64     `json:"id"`
	AccountID       int64     `json:"account_id"`
	ExternalID      string    `json:"external_id"`
	ConversationID  string    `json:"conversation_id"`
	SenderID        string    `json:"sender_id"`
	BuyerName       string    `json:"buyer_name"`
	ItemID          string    `json:"item_id"`
	Direction       string    `json:"direction"` // in | out | system
	Content         string    `json:"content"`
	Handled         bool      `json:"handled"`
	CreatedAt       time.Time `json:"created_at"`
	MsgType         string    `json:"msg_type"`
	Source          string    `json:"source"`
	PayloadJSON     string    `json:"payload_json"`
	SenderNick      string    `json:"sender_nick"`
	PlatformVersion int64     `json:"platform_version"`
}

// ChatConversation mirrors the `chat_conversations` table.
type ChatConversation struct {
	ID                   int64      `json:"id"`
	AccountID            int64      `json:"account_id"`
	ConversationID       string     `json:"conversation_id"`
	Role                 string     `json:"role"` // seller | buyer
	BuyerID              string     `json:"buyer_id"`
	BuyerNick            string     `json:"buyer_nick"`
	BuyerAvatar          string     `json:"buyer_avatar"`
	ItemID               string     `json:"item_id"`
	ItemTitle            string     `json:"item_title"`
	ItemImage            string     `json:"item_image"`
	LastMessage          string     `json:"last_message"`
	LastMessageAt        *time.Time `json:"last_message_at"`
	LastMessageDirection string     `json:"last_message_direction"`
	UnreadCount          int        `json:"unread_count"`
	MessageCount         int        `json:"message_count"`
	OrderNo              string     `json:"order_no"`
	PlatformVersion      int64      `json:"platform_version"`
	SortIndex            int64      `json:"sort_index"`
	HistoryComplete      bool       `json:"history_complete"`
	HistorySyncedAt      *time.Time `json:"history_synced_at"`
	LastReadAt           *time.Time `json:"last_read_at"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// ChatSyncState mirrors the `chat_sync_states` table.
type ChatSyncState struct {
	ID                 int64      `json:"id"`
	AccountID          int64      `json:"account_id"`
	Status             string     `json:"status"`
	Mode               string     `json:"mode"`
	Phase              string     `json:"phase"`
	ConversationsTotal int        `json:"conversations_total"`
	ConversationsDone  int        `json:"conversations_done"`
	MessagesImported   int        `json:"messages_imported"`
	MessagesSkipped    int        `json:"messages_skipped"`
	StartedAt          *time.Time `json:"started_at"`
	FinishedAt         *time.Time `json:"finished_at"`
	LastSuccessAt      *time.Time `json:"last_success_at"`
	LastIncrementalAt  *time.Time `json:"last_incremental_at"`
	HistoryImportedAt  *time.Time `json:"history_imported_at"`
	Error              string     `json:"error"`
	RiskPausedUntil    *time.Time `json:"risk_paused_until"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// Order mirrors the `orders` table (including the new `channel` column).
type Order struct {
	ID             int64      `json:"id"`
	AccountID      int64      `json:"account_id"`
	OrderNo        string     `json:"order_no"`
	ProductID      *int64     `json:"product_id"`
	ItemID         string     `json:"item_id"`
	ItemTitle      string     `json:"item_title"`
	ItemImage      string     `json:"item_image"`
	BuyerID        string     `json:"buyer_id"`
	BuyerNick      string     `json:"buyer_nick"`
	ConversationID string     `json:"conversation_id"`
	Amount         float64    `json:"amount"`
	Quantity       int        `json:"quantity"`
	Status         string     `json:"status"`
	Source         string     `json:"source"`
	Channel           string     `json:"channel"` // xianyu | sellauth | digiseller | inbound | redeem
	AttributionSource string     `json:"attribution_source"`
	ExperimentID      *int64     `json:"experiment_id"`
	SKUSpec           string     `json:"sku_spec"`
	IsHistory      bool       `json:"is_history"`
	OrderCreatedAt *time.Time `json:"order_created_at"`
	PaidAt         *time.Time `json:"paid_at"`
	ShippedAt      *time.Time `json:"shipped_at"`
	CompletedAt    *time.Time `json:"completed_at"`
	RefundAt       *time.Time `json:"refund_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	RatedAt        *time.Time `json:"rated_at"`
	NudgeSentAt    *time.Time `json:"nudge_sent_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// SyncState mirrors the `sync_states` table.
type SyncState struct {
	ID              int64      `json:"id"`
	AccountID       int64      `json:"account_id"`
	Running         bool       `json:"running"`
	Status          string     `json:"status"`
	Scope           string     `json:"scope"`
	Mode            string     `json:"mode"`
	Phase           string     `json:"phase"`
	Percent         int        `json:"percent"`
	CursorJSON      string     `json:"cursor_json"`
	CountsJSON      string     `json:"counts_json"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	LastSyncAt      *time.Time `json:"last_sync_at"`
	LastFullSyncAt  *time.Time `json:"last_full_sync_at"`
	RiskPausedUntil *time.Time `json:"risk_paused_until"`
	Error           string     `json:"error"`
	Message         string     `json:"message"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// InventoryItem mirrors the `inventory_items` table.
type InventoryItem struct {
	ID            int64      `json:"id"`
	ProductID     int64      `json:"product_id"`
	Content       string     `json:"content"`
	ContentHash   string     `json:"content_hash"`
	OrderID       *int64     `json:"order_id"`
	OrderNo       string     `json:"order_no"`
	ConsumedAt    *time.Time `json:"consumed_at"`
	ExpiresAt     *time.Time `json:"expires_at"`
	BatchTag      string     `json:"batch_tag"`
	Status        string     `json:"status"` // available | locked | consumed | expired
	LockedOrderID *int64     `json:"locked_order_id"`
	LockedOrderNo string     `json:"locked_order_no"`
	LockedSKUKey  string     `json:"locked_sku_key"`
	LockedAt      *time.Time `json:"locked_at"`
	LockExpiresAt *time.Time `json:"lock_expires_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Fulfillment mirrors the `fulfillments` table.
type Fulfillment struct {
	ID                int64      `json:"id"`
	OrderID           int64      `json:"order_id"`
	OrderNo           string     `json:"order_no"`
	SKUKey            string     `json:"sku_key"`
	Status            string     `json:"status"`
	Mode              string     `json:"mode"`
	ExternalOrderID   string     `json:"external_order_id"`
	DeliveredContent  string     `json:"delivered_content"`
	ShipConfirmed     bool       `json:"ship_confirmed"`
	MsgSent           bool       `json:"msg_sent"`
	Error             string     `json:"error"`
	ErrorCategory     string     `json:"error_category"`
	ErrorCode         string     `json:"error_code"`
	Retryable         bool       `json:"retryable"`
	FailedStage       string     `json:"failed_stage"`
	RetryCount        int        `json:"retry_count"`
	LastErrorAt       *time.Time `json:"last_error_at"`
	SupplierID        *int64     `json:"supplier_id"`
	CostCNY           *float64   `json:"cost_cny"`
	UpstreamStatus    string     `json:"upstream_status"`
	SubDeliveriesJSON string     `json:"sub_deliveries_json,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// FulfillmentSlot mirrors the `fulfillment_slots` per-unit slot ledger table.
type FulfillmentSlot struct {
	ID                  int64     `json:"id"`
	FulfillmentID       int64     `json:"fulfillment_id"`
	OrderNo             string    `json:"order_no"`
	SKUKey              string    `json:"sku_key"`
	SlotIndex           int       `json:"slot_index"`
	State               string    `json:"state"` // claimed | locked | delivered | rolled_back
	InventoryItemID     *int64    `json:"inventory_item_id"`
	SupplierID          *int64    `db:"supplier_id" json:"supplier_id"`
	UpstreamSKU         string    `db:"upstream_sku" json:"upstream_sku"`
	UpstreamOrderID     string    `json:"upstream_order_id"`
	ContentCipherOrText string    `json:"content_cipher_or_text"`
	CostCNY             *float64  `json:"cost_cny"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// AdminSession mirrors the `admin_sessions` table.
type AdminSession struct {
	TokenHash string    `json:"token_hash"`
	CSRFToken string    `json:"csrf_token"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// Setting mirrors the `settings` table.
type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// AuditLog mirrors the `audit_logs` table.
type AuditLog struct {
	ID        int64     `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

// QrLoginSession mirrors the `qr_login_sessions` table.
type QrLoginSession struct {
	SessionID string    `json:"session_id"`
	StateJSON string    `json:"state_json"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// ChannelConfig mirrors the new `channel_configs` table for multi-channel sales hubs.
type ChannelConfig struct {
	ID             int64      `json:"id"`
	Code           string     `json:"code"`
	Name           string     `json:"name"`
	Kind           string     `json:"kind"` // sellauth | digiseller | inbound
	Enabled        bool       `json:"enabled"`
	Secret         string     `json:"-"`
	APIKey         string     `json:"-"`
	ConfigJSON     string     `json:"config_json"`
	FeeRate        float64    `json:"fee_rate"`
	FeeCapCNY      *float64   `json:"fee_cap_cny"`
	LastSyncAt     *time.Time `db:"last_sync_at" json:"last_sync_at"`
	LastSyncStatus string     `db:"last_sync_status" json:"last_sync_status"`
	LastSyncError  string     `db:"last_sync_error" json:"last_sync_error"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// ProductSupplierBinding mirrors the `product_supplier_bindings` table for 1:N supplier/SKU bindings.
type ProductSupplierBinding struct {
	ID                 int64      `db:"id" json:"id"`
	ProductID          int64      `db:"product_id" json:"product_id"`
	SupplierID         int64      `db:"supplier_id" json:"supplier_id"`
	UpstreamSKU        string     `db:"upstream_sku" json:"upstream_sku"`
	SupplierParamsJSON string     `db:"supplier_params_json" json:"supplier_params_json"`
	Priority           int        `db:"priority" json:"priority"`
	WarrantyTier       string     `db:"warranty_tier" json:"warranty_tier"`
	DeliveryMethod     string     `db:"delivery_method" json:"delivery_method"`
	Enabled            bool       `db:"enabled" json:"enabled"`
	Verified           bool       `db:"verified" json:"verified"`
	LastCostCNY        *float64   `db:"last_cost_cny" json:"last_cost_cny"`
	LastStock          *int       `db:"last_stock" json:"last_stock"`
	LastCheckedAt      *time.Time `db:"last_checked_at" json:"last_checked_at"`
	LastError          string     `db:"last_error" json:"last_error"`
	CreatedAt          time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt          time.Time  `db:"updated_at" json:"updated_at"`
}

// ChannelSyncLog mirrors the `channel_sync_logs` table for outbound multi-channel sync telemetry.
type ChannelSyncLog struct {
	ID             int64     `db:"id" json:"id"`
	ChannelID      int64     `db:"channel_id" json:"channel_id"`
	ChannelCode    string    `db:"channel_code" json:"channel_code"`
	ProductID      *int64    `db:"product_id" json:"product_id"`
	SKUCode        string    `db:"sku_code" json:"sku_code"`
	ExternalItemID string    `db:"external_item_id" json:"external_item_id"`
	Reason         string    `db:"reason" json:"reason"`
	Status         string    `db:"status" json:"status"`
	Detail         string    `db:"detail" json:"detail"`
	DurationMs     int64     `db:"duration_ms" json:"duration_ms"`
	CreatedAt      time.Time `db:"created_at" json:"created_at"`
}

// RedeemCode mirrors the new `redeem_codes` table for self-service redemption.
type RedeemCode struct {
	ID               int64      `json:"id"`
	Code             string     `json:"code"`
	ProductID        int64      `json:"product_id"`
	BatchID          string     `json:"batch_id"`
	Channel          string     `json:"channel"`
	PriceCNY         float64    `json:"price_cny"`
	Status           string     `json:"status"` // unused | redeemed | revoked
	OrderID          *int64     `json:"order_id"`
	DeliveredContent string     `json:"delivered_content"`
	RedeemedAt       *time.Time `json:"redeemed_at"`
	RedeemedIP       string     `json:"redeemed_ip"`
	ExpiresAt        *time.Time `json:"expires_at"`
	CreatedAt        time.Time  `json:"created_at"`
}

// ComplianceRule mirrors the `compliance_rules` table for DB-persisted sensitive rules and whitelists.
type ComplianceRule struct {
	ID             int64  `json:"id"`
	Term           string `json:"term"`
	Mode           string `json:"mode"`            // rule | whitelist
	Category       string `json:"category"`        // redline | traffic_diversion | exaggeration | ai_search_blocked | custom
	Severity       string `json:"severity"`        // high | medium | low
	Penalty        int    `json:"penalty"`
	Replacement    string `json:"replacement"`
	Reason         string `json:"reason"`
	EvidenceSource string `json:"evidence_source"` // official_rule | search_verified | audit_learned | custom
	Enabled        bool   `json:"enabled"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// ItemDailyMetric mirrors the `item_daily_metrics` table for daily growth snapshots.
type ItemDailyMetric struct {
	ID               int64   `json:"id"`
	AccountID        int64   `json:"account_id"`
	ItemID           string  `json:"item_id"`
	MetricDate       string  `json:"metric_date"`
	ExposureCount    int     `json:"exposure_count"`
	ViewCount        int     `json:"view_count"`
	WantCount        int     `json:"want_count"`
	DeltaExposure    int     `json:"delta_exposure"`
	DeltaView        int     `json:"delta_view"`
	DeltaWant        int     `json:"delta_want"`
	ExposureDegraded bool    `json:"exposure_degraded"`
	ConsultCount     int     `json:"consult_count"`
	OrderCount       int     `json:"order_count"`
	RefundCount      int     `json:"refund_count"`
	PriceCNY         float64 `json:"price_cny"`
	Status           string  `json:"status"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

// GrowthExperiment mirrors the `growth_experiments` ledger table.
type GrowthExperiment struct {
	ID                 int64   `json:"id"`
	Channel            string  `json:"channel"`
	ExperimentType     string  `json:"experiment_type"`
	Hypothesis         string  `json:"hypothesis"`
	TargetRef          string  `json:"target_ref"`
	BudgetBucket       string  `json:"budget_bucket"`
	BudgetCapCNY       float64 `json:"budget_cap_cny"`
	BeforeSnapshotJSON string  `json:"before_snapshot_json"`
	SuccessMetric      string  `json:"success_metric"`
	KillCondition      string  `json:"kill_condition"`
	Status             string  `json:"status"`
	ResultJSON         string  `json:"result_json"`
	StartAt            *string `json:"start_at"`
	EvalAt             *string `json:"eval_at"`
	EndedAt            *string `json:"ended_at"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

// OptimizationPlaybook mirrors the `optimization_playbooks` table.
type OptimizationPlaybook struct {
	ID          int64   `json:"id"`
	Channel     string  `json:"channel"`
	Category    string  `json:"category"`
	PatternType string  `json:"pattern_type"`
	Title       string  `json:"title"`
	RuleJSON    string  `json:"rule_json"`
	WinCount    int     `json:"win_count"`
	LossCount   int     `json:"loss_count"`
	Confidence  float64 `json:"confidence"`
	Active      bool    `json:"active"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
}

// BudgetBucket mirrors the `budget_buckets` table enforcing isolated monthly experiment caps.
type BudgetBucket struct {
	Code                string  `json:"code"`
	Name                string  `json:"name"`
	MonthlyCapUSD       float64 `json:"monthly_cap_usd"`
	SpentUSD            float64 `json:"spent_usd"`
	SingleCapUSD        float64 `json:"single_cap_usd"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	Paused              bool    `json:"paused"`
	PauseReason         string  `json:"pause_reason"`
	UpdatedAt           string  `json:"updated_at"`
}
