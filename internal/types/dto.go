package types

import (
	"context"
	"time"
)

// SupplierContext is a stateless DB row snapshot passed into a SupplierAdapter.
type SupplierContext struct {
	ID      int64          `json:"id"`
	Name    string         `json:"name"`
	Adapter string         `json:"adapter"`
	BaseURL string         `json:"base_url"`
	APIKey  string         `json:"-"`
	Config  map[string]any `json:"config"`
}

// Secrets returns secret values from this supplier context for redaction.
func (c SupplierContext) Secrets() []string {
	var out []string
	if c.APIKey != "" {
		out = append(out, c.APIKey)
	}
	if headers, ok := c.Config["headers"].(map[string]any); ok {
		for _, v := range headers {
			if s, ok := v.(string); ok && len(s) >= 8 {
				out = append(out, s)
			}
		}
	}
	return out
}

// UpstreamProduct represents a live product quote from a supplier.
type UpstreamProduct struct {
	SKU                  string         `json:"sku"`
	Name                 string         `json:"name"`
	Price                *float64       `json:"price"`
	Currency             string         `json:"currency"`
	PriceCNY             *float64       `json:"price_cny"`
	Stock                *int           `json:"stock"`
	InStock              *bool          `json:"in_stock"`
	RequiresEmail        bool           `json:"requires_email"`
	DeliveryType         string         `json:"delivery_type"`
	ImageURL             string         `json:"image_url"`
	ProductURL           string         `json:"product_url,omitempty"`
	Description          string         `json:"description,omitempty"`
	DeliveryInstructions string         `json:"delivery_instructions,omitempty"`
	Category             string         `json:"category,omitempty"`
	Duration             string         `json:"duration,omitempty"`
	Region               string         `json:"region,omitempty"`
	Warranty             string         `json:"warranty,omitempty"`
	RequiredParams       []string       `json:"required_params,omitempty"`
	AutoDelivery         *bool          `json:"auto_delivery,omitempty"`
	Raw                  map[string]any `json:"raw,omitempty"`
}

// BalanceResult represents a supplier balance or connectivity probe response.
type BalanceResult struct {
	OK         bool     `json:"ok"`
	Amount     *float64 `json:"amount"`
	Currency   string   `json:"currency"`
	StatusCode int      `json:"status_code,omitempty"`
	Message    string   `json:"message,omitempty"`
	Error      string   `json:"error,omitempty"`
	LatencyMS  int64    `json:"latency_ms,omitempty"`
}

// PurchaseRequest encapsulates parameters for buying from a supplier.
type PurchaseRequest struct {
	SKU            string         `json:"sku"`
	Quantity       int            `json:"quantity"`
	IdempotencyKey string         `json:"idempotency_key"`
	OrderCtx       map[string]any `json:"order_ctx,omitempty"`
	Params         map[string]any `json:"params,omitempty"`
}

// PurchaseResult represents the result of an upstream purchase or order lookup.
type PurchaseResult struct {
	UpstreamOrderID string   `json:"upstream_order_id"`
	Status          string   `json:"status"` // "delivered" | "pending"
	Content         string   `json:"content"`
	Cost            *float64 `json:"cost,omitempty"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	RawStatus       string   `json:"raw_status,omitempty"`
}

// SupplierError is a structured machine-readable error returned by suppliers.
type SupplierError struct {
	Code            string
	Message         string
	StatusCode      int
	Ambiguous       bool
	UpstreamOrderID string
	RawStatus       string
}

func (e *SupplierError) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// SupplierCapabilities describes what operations an adapter supports.
type SupplierCapabilities struct {
	Balance     bool `json:"balance"`
	Catalog     bool `json:"catalog"`
	PriceLookup bool `json:"price_lookup"`
	OrderLookup bool `json:"order_lookup"`
}

// SupplierAdapter is the interface implemented by upstream supplier integrations.
type SupplierAdapter interface {
	Key() string
	Label() string
	Capabilities() SupplierCapabilities
	Balance(ctx context.Context) (*BalanceResult, error)
	Test(ctx context.Context) (*BalanceResult, error)
	GetProduct(ctx context.Context, sku string) (*UpstreamProduct, error)
	ListProducts(ctx context.Context) ([]UpstreamProduct, error)
	Purchase(ctx context.Context, req PurchaseRequest) (*PurchaseResult, error)
	LookupOrder(ctx context.Context, upstreamOrderID string) (*PurchaseResult, error)
}

// ComplianceHit represents a single sensitive/banned keyword match in listing text.
type ComplianceHit struct {
	Term           string `json:"term"`
	Category       string `json:"category"` // redline | traffic_diversion | exaggeration | ai_search_blocked | custom
	Severity       string `json:"severity"` // high | medium | low
	Field          string `json:"field"`    // title | description | delivery_template
	Replacement    string `json:"replacement"`
	Reason         string `json:"reason,omitempty"`
	EvidenceSource string `json:"evidence_source,omitempty"`
	Suggestion     string `json:"suggestion,omitempty"`
	Position       int    `json:"position"`
	MatchedText    string `json:"matched_text"`
}

// ComplianceScanResult summarizes a listing compliance scan.
type ComplianceScanResult struct {
	Passed               bool            `json:"passed"`
	Score                int             `json:"score"` // 0-100
	Hits                 []ComplianceHit `json:"hits"`
	Warnings             []string        `json:"warnings,omitempty"`
	SanitizedTitle       string          `json:"sanitized_title"`
	SanitizedDescription string          `json:"sanitized_description"`
}

// ComplianceRuleDTO represents a DB-persisted compliance rule or whitelist entry.
type ComplianceRuleDTO struct {
	ID             int64  `json:"id"`
	Term           string `json:"term"`
	Mode           string `json:"mode"` // rule | whitelist
	Category       string `json:"category"`
	Severity       string `json:"severity"`
	Penalty        int    `json:"penalty"`
	Replacement    string `json:"replacement"`
	Reason         string `json:"reason"`
	EvidenceSource string `json:"evidence_source"` // official_rule | search_verified | audit_learned | custom
	Enabled        bool   `json:"enabled"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// KeywordProbeResult represents a live Goofish keyword search visibility probe result.
type KeywordProbeResult struct {
	Keyword        string   `json:"keyword"`
	Verdict        string   `json:"verdict"` // visible | blocked | shadow_filtered
	Count          int      `json:"count"`
	BookNoiseCount int      `json:"book_noise_count"`
	MedianPriceCNY *float64 `json:"median_price_cny"`
	SampleTitles   []string `json:"sample_titles"`
	AlreadyInRules bool     `json:"already_in_rules"`
	Message        string   `json:"message"`
}

// AuditingItemDiagnosis summarizes compliance scan hits on an auditing or offline item.
type AuditingItemDiagnosis struct {
	ItemID    string          `json:"item_id"`
	AccountID int64           `json:"account_id"`
	Title     string          `json:"title"`
	Status    string          `json:"status"`
	Score     int             `json:"score"`
	Verdict   string          `json:"verdict"`
	Hits      []ComplianceHit `json:"hits"`
}

// AuditCandidateTerm represents a candidate term present in auditing items but absent from online items.
type AuditCandidateTerm struct {
	Term          string   `json:"term"`
	AuditingCount int      `json:"auditing_count"`
	OnlineCount   int      `json:"online_count"`
	SampleTitles  []string `json:"sample_titles"`
}

// AuditInsightsResult aggregates in-store auditing vs online empirical diff.
type AuditInsightsResult struct {
	OnlineCount    int                     `json:"online_count"`
	AuditingCount  int                     `json:"auditing_count"`
	OfflineCount   int                     `json:"offline_count"`
	DiagnosedItems []AuditingItemDiagnosis `json:"diagnosed_items"`
	CandidateTerms []AuditCandidateTerm    `json:"candidate_terms"`
}

// EvidenceMessage is a chat message included in a dispute evidence pack.
type EvidenceMessage struct {
	Direction string `json:"direction"`
	Sender    string `json:"sender"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}

// EvidencePack bundles order, fulfillment, warranty, and chat logs for dispute resolution.
type EvidencePack struct {
	OrderNo          string            `json:"order_no"`
	Channel          string            `json:"channel"`
	AccountID        int64             `json:"account_id"`
	BuyerNick        string            `json:"buyer_nick"`
	ItemTitle        string            `json:"item_title"`
	AmountCNY        float64           `json:"amount_cny"`
	WarrantyType     string            `json:"warranty_type"`
	OrderStatus      string            `json:"order_status"`
	FulfillmentState string            `json:"fulfillment_status"`
	FulfillmentMode  string            `json:"fulfillment_mode,omitempty"`
	DeliveredContent string            `json:"delivered_content,omitempty"`
	PaidAt           string            `json:"paid_at,omitempty"`
	ShippedAt        string            `json:"shipped_at,omitempty"`
	CompletedAt      string            `json:"completed_at,omitempty"`
	Messages         []EvidenceMessage `json:"messages"`
	GeneratedAt      time.Time         `json:"generated_at"`
	MarkdownSummary  string            `json:"markdown_summary"`
}

// ChannelProfitBreakdown holds profit metrics for a single sales channel.
type ChannelProfitBreakdown struct {
	Channel      string  `json:"channel"`
	OrderCount   int     `json:"order_count"`
	RevenueCNY   float64 `json:"revenue_cny"`
	CostCNY      float64 `json:"cost_cny"`
	ChannelFee   float64 `json:"channel_fee_cny"`
	RefundCNY    float64 `json:"refund_cny"`
	NetProfitCNY float64 `json:"net_profit_cny"`
	MarginPct    float64 `json:"margin_pct"`
}

// ProfitSummary aggregates financial metrics across channels and time windows.
type ProfitSummary struct {
	Range        string                   `json:"range"` // today | 7d | 30d | all
	OrderCount   int                      `json:"order_count"`
	RevenueCNY   float64                  `json:"revenue_cny"`
	CostCNY      float64                  `json:"cost_cny"`
	ChannelFee   float64                  `json:"channel_fee_cny"`
	RefundCNY    float64                  `json:"refund_cny"`
	NetProfitCNY float64                  `json:"net_profit_cny"`
	MarginPct    float64                  `json:"margin_pct"`
	ByChannel    []ChannelProfitBreakdown `json:"by_channel"`
}

// APIError is the standard JSON error envelope returned by HTTP handlers.
type APIError struct {
	Detail string `json:"detail"`
	Code   string `json:"code,omitempty"`
}

// PageResponse is a generic paginated API response wrapper.
type PageResponse[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}
