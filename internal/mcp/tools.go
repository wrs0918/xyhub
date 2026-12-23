package mcp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/analytics"
	"github.com/wrs0918/xyhub/internal/autopilot"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// ToolDef describes an MCP tool schema.
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Annotations map[string]any `json:"annotations,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

var toolDefs = []ToolDef{
	{
		Name:        "system_status",
		Description: "获取 xyhub 全局运行状态、账号数、在售/下架商品、订单统计与最近审计日志。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"audit_limit": map[string]any{"type": "integer", "default": 10},
			},
		},
	},
	{
		Name:        "list_accounts",
		Description: "列出所有已配置的闲鱼卖家账号及其连接状态与自动化开关。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "manage_account",
		Description: "管理闲鱼账号：add / toggle / delete。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":        map[string]any{"type": "string", "enum": []string{"add", "toggle", "delete"}},
				"account_id":    map[string]any{"type": "integer"},
				"nickname":      map[string]any{"type": "string"},
				"cookie":        map[string]any{"type": "string"},
				"enabled":       map[string]any{"type": "boolean"},
				"auto_delivery": map[string]any{"type": "boolean"},
			},
		},
	},
	{
		Name:        "list_items",
		Description: "查询闲鱼在售/审核中/下架/已归档商品列表。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account_id": map[string]any{"type": "integer"},
				"status":     map[string]any{"type": "string", "enum": []string{"all", "online", "auditing", "offline", "sold", "draft", "archived"}},
				"keyword":    map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "manage_item",
		Description: "操作闲鱼线上商品：shelve / unshelve / polish / bind / edit（edit 默认 dry_run=true 且受 7 天冷却与合规校验保护）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action", "item_id"},
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []string{"shelve", "unshelve", "polish", "bind", "edit"}},
				"item_id":     map[string]any{"type": "string"},
				"account_id":  map[string]any{"type": "integer"},
				"product_id":  map[string]any{"type": "integer"},
				"price_cny":   map[string]any{"type": "number"},
				"quantity":    map[string]any{"type": "integer"},
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"image_paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"dry_run":     map[string]any{"type": "boolean", "default": true},
				"force":       map[string]any{"type": "boolean", "default": false},
			},
		},
	},
	{
		Name:        "list_products",
		Description: "列出所有自动发货商品规则及其库存统计。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "manage_product",
		Description: "创建、更新或删除自动发货商品规则（create / update / delete），支持 faq_guide、利润保护、缺货策略与 Webhook 配置。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":                 map[string]any{"type": "string", "enum": []string{"create", "update", "delete"}},
				"product_id":             map[string]any{"type": "integer"},
				"sku_code":               map[string]any{"type": "string"},
				"name":                   map[string]any{"type": "string"},
				"description":            map[string]any{"type": "string"},
				"default_price_cny":      map[string]any{"type": "number"},
				"min_price_cny":          map[string]any{"type": "number"},
				"delivery_mode":          map[string]any{"type": "string", "enum": []string{"stock", "text", "supplier", "webhook"}},
				"delivery_method":        map[string]any{"type": "string"},
				"delivery_template":      map[string]any{"type": "string"},
				"faq_guide":              map[string]any{"type": "string"},
				"title_keywords":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"supplier_id":            map[string]any{"type": "integer"},
				"upstream_sku":           map[string]any{"type": "string"},
				"supplier_params":        map[string]any{"type": "object"},
				"margin_guard":           map[string]any{"type": "boolean"},
				"min_profit_cny":         map[string]any{"type": "number"},
				"max_cost_cny":           map[string]any{"type": "number"},
				"warranty_type":          map[string]any{"type": "string"},
				"oos_strategy":           map[string]any{"type": "string", "enum": []string{"", "price_hike", "downshelf", "alert_only"}},
				"oos_hike_price_cny":     map[string]any{"type": "number"},
				"auto_downshelf_on_oos":  map[string]any{"type": "boolean"},
				"active":                 map[string]any{"type": "boolean"},
				"webhook_url":            map[string]any{"type": "string"},
				"webhook_method":         map[string]any{"type": "string"},
				"webhook_headers":        map[string]any{"type": "object"},
				"webhook_body_template":  map[string]any{"type": "string"},
				"webhook_response_field": map[string]any{"type": "string"},
				"webhook_timeout_sec":    map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:        "manage_product_bindings",
		Description: "管理商品的多供货商货源绑定（list / create / update / delete / verify），支持同质保与同发货方式校验及实测验证。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action", "product_id"},
			"properties": map[string]any{
				"action":          map[string]any{"type": "string", "enum": []string{"list", "create", "update", "delete", "verify"}},
				"product_id":      map[string]any{"type": "integer"},
				"binding_id":      map[string]any{"type": "integer"},
				"supplier_id":     map[string]any{"type": "integer"},
				"upstream_sku":    map[string]any{"type": "string"},
				"priority":        map[string]any{"type": "integer"},
				"warranty_tier":   map[string]any{"type": "string"},
				"delivery_method": map[string]any{"type": "string"},
				"enabled":         map[string]any{"type": "boolean"},
				"verified":        map[string]any{"type": "boolean"},
				"supplier_params": map[string]any{"type": "object"},
			},
		},
	},
	{
		Name:        "manage_supplier",
		Description: "查询、配置或测试上游货源供货商（list / create / update / delete / catalog / test），自动脱敏与合并秘钥并校验 SSRF。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []string{"list", "create", "update", "delete", "catalog", "test"}},
				"supplier_id": map[string]any{"type": "integer"},
				"name":        map[string]any{"type": "string"},
				"adapter":     map[string]any{"type": "string"},
				"base_url":    map[string]any{"type": "string"},
				"api_key":     map[string]any{"type": "string"},
				"enabled":     map[string]any{"type": "boolean"},
				"config_json": map[string]any{"type": "string"},
				"config":      map[string]any{"type": "object"},
				"query":       map[string]any{"type": "string"},
				"limit":       map[string]any{"type": "integer", "default": 50},
			},
		},
	},
	{
		Name:        "list_orders",
		Description: "查询多渠道订单列表（支持按状态、渠道筛选）。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status":  map[string]any{"type": "string"},
				"channel": map[string]any{"type": "string"},
				"limit":   map[string]any{"type": "integer", "default": 50},
			},
		},
	},
	{
		Name:        "fulfill_order",
		Description: "触发指定订单的自动发货（默认 dry_run=true 预览）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"order_id"},
			"properties": map[string]any{
				"order_id":    map[string]any{"type": "integer"},
				"dry_run":     map[string]any{"type": "boolean", "default": true},
				"force_retry": map[string]any{"type": "boolean", "default": false},
			},
		},
	},
	{
		Name:        "list_listings",
		Description: "列出待发布商品草稿与预设商品卡片。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "manage_listing",
		Description: "管理商品发布草稿（create / approve / publish / delete），publish 默认 dry_run=true 试运行预览。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":          map[string]any{"type": "string", "enum": []string{"create", "approve", "publish", "delete"}},
				"listing_id":      map[string]any{"type": "integer"},
				"account_id":      map[string]any{"type": "integer"},
				"product_id":      map[string]any{"type": "integer"},
				"title":           map[string]any{"type": "string"},
				"description":     map[string]any{"type": "string"},
				"price_cny":       map[string]any{"type": "number"},
				"quantity":        map[string]any{"type": "integer"},
				"category_id":     map[string]any{"type": "string"},
				"image_paths":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"dry_run":         map[string]any{"type": "boolean", "default": true},
				"allow_duplicate": map[string]any{"type": "boolean", "default": false},
			},
		},
	},
	{
		Name:        "manage_inventory",
		Description: "查询或批量入库卡密库存（list / import）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string", "enum": []string{"list", "import"}},
				"product_id": map[string]any{"type": "integer"},
				"lines":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
	},
	{
		Name:        "manage_rules",
		Description: "管理自动回复关键词规则（list / create / delete）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string", "enum": []string{"list", "create", "delete"}},
				"rule_id":    map[string]any{"type": "integer"},
				"keyword":    map[string]any{"type": "string"},
				"reply_text": map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "list_conversations",
		Description: "查询站内买家会话列表（支持按账号、角色、关键词、未读状态过滤及 AI 静音状态查看）。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account_id":  map[string]any{"type": "integer"},
				"role":        map[string]any{"type": "string"},
				"q":           map[string]any{"type": "string"},
				"unread_only": map[string]any{"type": "boolean"},
				"limit":       map[string]any{"type": "integer", "default": 30},
				"offset":      map[string]any{"type": "integer", "default": 0},
			},
		},
	},
	{
		Name:        "list_messages",
		Description: "查询指定会话的站内消息历史（含语音转写、图片、视频及系统消息）。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"conversation_id"},
			"properties": map[string]any{
				"account_id":      map[string]any{"type": "integer"},
				"conversation_id": map[string]any{"type": "string"},
				"limit":           map[string]any{"type": "integer", "default": 50},
			},
		},
	},
	{
		Name:        "send_message",
		Description: "通过闲鱼站内 IM 向买家发送文本消息（默认 dry_run=true 预览）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"account_id", "conversation_id", "receiver_id", "content"},
			"properties": map[string]any{
				"account_id":      map[string]any{"type": "integer"},
				"conversation_id": map[string]any{"type": "string"},
				"receiver_id":     map[string]any{"type": "string"},
				"content":         map[string]any{"type": "string"},
				"dry_run":         map[string]any{"type": "boolean", "default": true},
			},
		},
	},
	{
		Name:        "market_search",
		Description: "检索闲鱼同行在售商品行情并返回中位价与建议定价。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"keyword"},
			"properties": map[string]any{
				"keyword":    map[string]any{"type": "string"},
				"account_id": map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:        "scan_compliance",
		Description: "闲鱼商品标题/文案合规与违禁词扫描（红线违禁、站外引流、极限词、AI搜索屏蔽词）。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "order_evidence_pack",
		Description: "为指定订单一键生成闲鱼小法庭虚拟商品举证包与申诉 Markdown 话术。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"order_id"},
			"properties": map[string]any{
				"order_id": map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:        "profit_analytics",
		Description: "按渠道与 SKU 聚合统计真实风险调整后净利润（含渠道费率、质保风险准备金、退款损耗）。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"days": map[string]any{"type": "integer", "default": 30},
				"fx":   map[string]any{"type": "number", "default": 7.25},
			},
		},
	},
	{
		Name:        "manage_channels",
		Description: "管理多渠道分销接入配置（list / create / delete），支持 SellAuth、Digiseller/GGSel、通用入站 Webhook。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string", "enum": []string{"list", "create", "delete"}},
				"channel_id": map[string]any{"type": "integer"},
				"code":       map[string]any{"type": "string"},
				"name":       map[string]any{"type": "string"},
				"kind":       map[string]any{"type": "string"},
				"secret":     map[string]any{"type": "string"},
				"api_key":    map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "manage_redeem_codes",
		Description: "管理自助核销兑换码（list / generate / revoke）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":          map[string]any{"type": "string", "enum": []string{"list", "generate", "revoke"}},
				"product_id":      map[string]any{"type": "integer"},
				"count":           map[string]any{"type": "integer", "default": 5},
				"price_cny":       map[string]any{"type": "number"},
				"channel":         map[string]any{"type": "string", "default": "redeem"},
				"expires_in_days": map[string]any{"type": "integer"},
				"redeem_id":       map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:        "run_autopilot",
		Description: "查询或触发 AI 自动运营闭环：opportunities（只读选品池）/ scan（选品扫描）/ autolist_tick / growth_tick / zombie_relist_tick（scan 及 tick 类默认 dry_run=true 只读预览）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":  map[string]any{"type": "string", "enum": []string{"opportunities", "scan", "autolist_tick", "growth_tick", "zombie_relist_tick"}},
				"dry_run": map[string]any{"type": "boolean", "default": true},
				"status":  map[string]any{"type": "string"},
				"limit":   map[string]any{"type": "integer", "default": 50},
			},
		},
	},
	{
		Name:        "run_watchdog",
		Description: "查看或触发上游货源巡检与缺货保护（status / run）；run 默认 dry_run=true（仅只读探测，不触发改价/下架/推送）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":  map[string]any{"type": "string", "enum": []string{"status", "run"}},
				"dry_run": map[string]any{"type": "boolean", "default": true},
			},
		},
	},
}

// ToolDefinitions returns all registered MCP tool schemas.
func ToolDefinitions() []ToolDef {
	return toolDefs
}

func isKnownTool(name string) bool {
	for _, t := range toolDefs {
		if t.Name == name {
			return true
		}
	}
	return false
}

func argStr(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if n, ok := v.(json.Number); ok {
		return strings.TrimSpace(n.String())
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func argInt64(args map[string]any, key string, fallback int64) int64 {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int64(f)
		}
		return fallback
	case int64:
		return x
	case int:
		return int64(x)
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
	}
	if f, ok := suppliers.ToFloat(v); ok {
		return int64(f)
	}
	return fallback
}

func argFloat(args map[string]any, key string, fallback float64) float64 {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if f, ok := suppliers.ToFloat(v); ok {
		return f
	}
	return fallback
}

func argBool(args map[string]any, key string, fallback bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}

func argStringSlice(args map[string]any, key string) ([]string, bool, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, false, nil
	}
	switch x := raw.(type) {
	case []string:
		out := make([]string, 0, len(x))
		for _, item := range x {
			out = append(out, strings.TrimSpace(item))
		}
		return out, true, nil
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("%s 必须为字符串数组", key)
			}
			out = append(out, strings.TrimSpace(s))
		}
		return out, true, nil
	default:
		return nil, true, fmt.Errorf("%s 必须为字符串数组", key)
	}
}

func (h *Handler) staticRoot() string {
	if h != nil && h.Cfg != nil && strings.TrimSpace(h.Cfg.DataDir) != "" {
		return strings.TrimSpace(h.Cfg.DataDir)
	}
	return "data"
}

func (h *Handler) mtopOpts(accID int64) *xianyu.MTOPOptions {
	opts := &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(h.Store, accID),
	}
	if h.ConnMgr != nil && h.ConnMgr.MTOPOpts != nil {
		opts.BaseURL = h.ConnMgr.MTOPOpts.BaseURL
		opts.HTTPClient = h.ConnMgr.MTOPOpts.HTTPClient
	}
	return opts
}

func (h *Handler) loadAIConfig(ctx context.Context) xianyu.AIConfig {
	var fallback xianyu.AIConfig
	if h != nil && h.Cfg != nil {
		fallback = xianyu.AIConfig{
			BaseURL:  strings.TrimSpace(h.Cfg.AIBaseURL),
			APIKey:   strings.TrimSpace(h.Cfg.AIAPIKey),
			Model:    strings.TrimSpace(h.Cfg.AIModel),
			ProxyURL: strings.TrimSpace(h.Cfg.AIProxyURL),
		}
	}
	if h == nil || h.Store == nil {
		return fallback
	}
	return xianyu.LoadAICSConfig(ctx, h.Store, fallback).ToAIConfig()
}

func (h *Handler) coreEditCooldownDays(ctx context.Context) int {
	days := 7
	if h != nil && h.Store != nil {
		if raw, found, _ := h.Store.GetSetting(ctx, "core_edit_cooldown_days", ""); found {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 0 && n <= 30 {
				days = n
			}
		}
	}
	return days
}

func computeCooldownDaysLeft(lastCoreEditRaw string, cooldownDays int) (parsedPtr *string, daysLeft int) {
	trimmed := strings.TrimSpace(lastCoreEditRaw)
	if trimmed == "" {
		return nil, 0
	}
	parsedPtr = &trimmed
	if cooldownDays <= 0 {
		return parsedPtr, 0
	}
	t, err := db.ParseUTCTime(trimmed)
	if err != nil {
		return parsedPtr, 0
	}
	remain := time.Duration(cooldownDays)*24*time.Hour - db.NowUTC().Sub(t)
	if remain <= 0 {
		return parsedPtr, 0
	}
	days := int(remain.Hours()/24.0 + 0.9999)
	if days < 1 {
		days = 1
	}
	return parsedPtr, days
}

func isRedactedPlaceholder(v string) bool {
	trimmed := strings.TrimSpace(v)
	return strings.Contains(trimmed, security.Mask) || strings.Contains(strings.ToUpper(trimmed), "%2A%2A%2A")
}

// validateItemImagePath allows ONLY:
//   - /uploads/... or /listing_images/... paths resolving strictly inside dataDir
//   - http:// / https:// URLs passing security.ValidateURL (SSRF-safe, public only)
func validateItemImagePath(ctx context.Context, raw, dataDir string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("image_paths 包含无效空路径")
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		validated, err := security.ValidateURL(ctx, trimmed, security.SSRFOptions{
			AllowPrivate: false,
			ResolveDNS:   true,
			DNSTimeout:   5 * time.Second,
		})
		if err != nil {
			return "", fmt.Errorf("图片 URL 被拒绝: %w", err)
		}
		return validated, nil
	}
	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "\\") {
		return "", fmt.Errorf("image_paths 包含非法路径: %q", trimmed)
	}
	norm := strings.TrimPrefix(trimmed, "/")
	var subdir, rel string
	switch {
	case strings.HasPrefix(norm, "uploads/"):
		subdir = "uploads"
		rel = strings.TrimPrefix(norm, "uploads/")
	case strings.HasPrefix(norm, "listing_images/"):
		subdir = "listing_images"
		rel = strings.TrimPrefix(norm, "listing_images/")
	default:
		return "", fmt.Errorf("image_paths 本地路径仅允许 /uploads/... 或 /listing_images/...: %q", trimmed)
	}
	if rel == "" || strings.HasSuffix(rel, "/") {
		return "", fmt.Errorf("image_paths 文件路径不能为空: %q", trimmed)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("image_paths 禁止路径穿越: %q", trimmed)
		}
	}

	baseRoot := strings.TrimSpace(dataDir)
	if baseRoot == "" {
		baseRoot = "data"
	}
	absBase, err := filepath.Abs(baseRoot)
	if err != nil {
		return "", fmt.Errorf("解析 DataDir 失败: %w", err)
	}
	absSubdir := filepath.Join(absBase, subdir)
	absTarget := filepath.Join(absSubdir, filepath.FromSlash(rel))
	relToSub, err := filepath.Rel(absSubdir, absTarget)
	if err != nil || relToSub == "." || relToSub == ".." || strings.HasPrefix(relToSub, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("image_paths 越权访问目录: %q", trimmed)
	}

	if evalSub, err := filepath.EvalSymlinks(absSubdir); err == nil {
		if evalTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
			r, rErr := filepath.Rel(evalSub, evalTarget)
			if rErr != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("image_paths 禁止符号链接越权: %q", trimmed)
			}
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("image_paths 路径校验失败: %w", err)
		}
	}
	return "/" + subdir + "/" + rel, nil
}

func parseJSONPreserveMap(raw string) map[string]any {
	s := strings.TrimSpace(raw)
	if s == "" || s == "{}" || s == "null" {
		return map[string]any{}
	}
	var m map[string]any
	if err := xianyu.UnmarshalJSONPreserveInts([]byte(s), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func (h *Handler) dispatchTool(ctx context.Context, name string, args map[string]any) (any, error) {
	rdb := h.Store.Reader()
	switch name {
	case "system_status":
		autoEnabled, _ := h.Store.IsAutomationEnabled(ctx, h.Cfg.AutomationEnabled)
		var accTotal, accOnline, itemsOn, itemsAudit, itemsOff, ordersTotal int
		if err := rdb.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN ws_connected = 1 THEN 1 ELSE 0 END), 0) FROM accounts WHERE seller_type != 'channel'`).Scan(&accTotal, &accOnline); err != nil {
			return nil, fmt.Errorf("count accounts: %w", err)
		}
		if err := rdb.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN status='online' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN status='auditing' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN status='offline' THEN 1 ELSE 0 END),0) FROM platform_items WHERE status != 'deleted'`).Scan(&itemsOn, &itemsAudit, &itemsOff); err != nil {
			return nil, fmt.Errorf("count platform_items: %w", err)
		}
		if err := rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&ordersTotal); err != nil {
			return nil, fmt.Errorf("count orders: %w", err)
		}
		return map[string]any{
			"automation_enabled": autoEnabled,
			"accounts":           accTotal,
			"online_accounts":    accOnline,
			"items_online":       itemsOn,
			"items_auditing":     itemsAudit,
			"items_offline":      itemsOff,
			"orders_total":       ordersTotal,
		}, nil

	case "list_accounts":
		rows, err := rdb.QueryContext(ctx, `SELECT id, account_id, nickname, enabled, ws_connected, cookie_status FROM accounts WHERE seller_type != 'channel' ORDER BY id ASC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id int64
			var accKey, nick, cStatus string
			var enabled, ws bool
			if rows.Scan(&id, &accKey, &nick, &enabled, &ws, &cStatus) == nil {
				out = append(out, map[string]any{"id": id, "account_id": accKey, "nickname": nick, "enabled": enabled, "ws_connected": ws, "cookie_status": cStatus})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"accounts": out}, nil

	case "manage_account":
		act := argStr(args, "action")
		switch act {
		case "add":
			ck := argStr(args, "cookie")
			accKey := xianyu.ExtractAccountID(ck)
			if accKey == "" {
				return nil, fmt.Errorf("无效 Cookie")
			}
			nick := argStr(args, "nickname")
			if nick == "" {
				nick = "闲鱼账号_" + accKey
			}
			enabled := argBool(args, "enabled", true)
			autoDelivery := argBool(args, "auto_delivery", true)
			nowStr := db.FormatUTCTime(db.NowUTC())
			sealedCookie, err := h.Store.SealCookie(ck)
			if err != nil {
				return nil, err
			}
			res, err := h.Store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_delivery, status, cookie_status, created_at, updated_at) VALUES (?, ?, ?, 'personal', ?, ?, 'offline', 'valid', ?, ?)`, accKey, nick, sealedCookie, enabled, autoDelivery, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id, "account_id": accKey, "enabled": enabled, "auto_delivery": autoDelivery}, nil
		case "delete":
			id := argInt64(args, "account_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
			return map[string]any{"ok": err == nil, "deleted_id": id}, err
		default:
			id := argInt64(args, "account_id", 0)
			hasEnabled := args["enabled"] != nil
			hasAutoDelivery := args["auto_delivery"] != nil

			sets := []string{"updated_at = ?"}
			qArgs := []any{db.FormatUTCTime(db.NowUTC())}
			if hasEnabled || !hasAutoDelivery {
				sets = append(sets, "enabled = ?")
				qArgs = append(qArgs, argBool(args, "enabled", true))
			}
			if hasAutoDelivery {
				sets = append(sets, "auto_delivery = ?")
				qArgs = append(qArgs, argBool(args, "auto_delivery", true))
			}
			qArgs = append(qArgs, id)

			if _, err := h.Store.DB.ExecContext(ctx, "UPDATE accounts SET "+strings.Join(sets, ", ")+" WHERE id = ?", qArgs...); err != nil {
				return map[string]any{"ok": false, "id": id}, err
			}
			var enabled, autoDelivery bool
			if qErr := rdb.QueryRowContext(ctx, `SELECT enabled, auto_delivery FROM accounts WHERE id = ?`, id).Scan(&enabled, &autoDelivery); qErr != nil {
				enabled = argBool(args, "enabled", true)
				autoDelivery = argBool(args, "auto_delivery", true)
			}
			return map[string]any{"ok": true, "id": id, "enabled": enabled, "auto_delivery": autoDelivery}, nil
		}

	case "list_items":
		conds := []string{"status != 'deleted'"}
		qArgs := []any{}
		if accID := argInt64(args, "account_id", 0); accID > 0 {
			conds = append(conds, "account_id = ?")
			qArgs = append(qArgs, accID)
		}
		if st := strings.ToLower(argStr(args, "status")); st != "" && st != "all" {
			conds = append(conds, "status = ?")
			qArgs = append(qArgs, st)
		} else {
			conds = append(conds, "status != 'archived'")
		}
		if kw := argStr(args, "keyword"); kw != "" {
			like := "%" + kw + "%"
			conds = append(conds, "(title LIKE ? OR item_id LIKE ?)")
			qArgs = append(qArgs, like, like)
		}
		rows, err := rdb.QueryContext(ctx, `SELECT id, item_id, account_id, title, price_cny, status FROM platform_items WHERE `+strings.Join(conds, " AND ")+` ORDER BY id DESC LIMIT 100`, qArgs...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id, accID int64
			var itemID, title, status string
			var price float64
			if rows.Scan(&id, &itemID, &accID, &title, &price, &status) == nil {
				out = append(out, map[string]any{"id": id, "item_id": itemID, "account_id": accID, "title": title, "price_cny": price, "status": status})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"items": out}, nil

	case "manage_item":
		return h.handleMCPManageItem(ctx, rdb, args)

	case "list_products":
		rows, err := rdb.QueryContext(ctx, `SELECT id, sku_code, name, default_price_cny, delivery_mode, active FROM products ORDER BY id DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id int64
			var sku, pname, mode string
			var price float64
			var active bool
			if rows.Scan(&id, &sku, &pname, &price, &mode, &active) == nil {
				out = append(out, map[string]any{"id": id, "sku_code": sku, "name": pname, "default_price_cny": price, "delivery_mode": mode, "active": active})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"products": out}, nil

	case "manage_product":
		return h.handleMCPManageProduct(ctx, args)

	case "manage_product_bindings":
		return h.handleMCPManageProductBindings(ctx, rdb, args)

	case "manage_supplier":
		return h.handleMCPManageSupplier(ctx, rdb, args)

	case "list_orders":
		limit := int(argInt64(args, "limit", 50))
		if limit < 1 || limit > 200 {
			limit = 50
		}
		status := strings.TrimSpace(argStr(args, "status"))
		channel := strings.TrimSpace(argStr(args, "channel"))

		const (
			sqlTerminalClosedOrRefundedOrder = `LOWER(TRIM(COALESCE(o.status, ''))) IN ('closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭', 'refunded', '已退款')`
			sqlActiveRefundDisputeOrder      = `LOWER(TRIM(COALESCE(o.status, ''))) IN ('refund', 'refunding', 'dispute', 'after_sale', 'aftersale', '退款中', '退货中', '售后中')`
		)
		conds := []string{"1=1"}
		qArgs := []any{}
		if status != "" && !strings.EqualFold(status, "all") {
			switch strings.ToLower(status) {
			case "abnormal":
				conds = append(conds, "((NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) IN ('failed', 'delivery_pending', 'webhook_pending', 'pending_delivery')) OR ("+sqlActiveRefundDisputeOrder+"))")
			case "failed":
				conds = append(conds, "NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) = 'failed'")
			case "delivery_pending":
				conds = append(conds, "NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) IN ('delivery_pending', 'webhook_pending', 'pending_delivery')")
			case "refund", "refunded", "refunding":
				conds = append(conds, "LOWER(o.status) IN ('refund', 'refunded', 'refunding', 'dispute', 'after_sale', 'aftersale', '已退款', '退款中', '退货中', '售后中')")
			case "pending_ship", "paid", "wait_ship", "to_ship":
				conds = append(conds, "LOWER(o.status) IN ('paid', 'pending_ship', 'wait_ship', 'to_ship', 'wait_seller_send', '待发货', '已付款', '买家已付款', '等待卖家发货')")
			case "shipped", "delivered":
				conds = append(conds, "LOWER(o.status) IN ('shipped', 'delivered', '已发货', '待收货', '卖家已发货', '等待买家确认收货')")
			case "pending_rate", "wait_rate", "to_rate":
				conds = append(conds, "(LOWER(o.status) IN ('pending_rate', 'wait_rate', 'to_rate', '待评价') OR (LOWER(o.status) IN ('completed', '交易成功') AND o.rated_at IS NULL))")
			case "completed", "success", "finished":
				conds = append(conds, "LOWER(o.status) IN ('completed', 'success', 'finished', 'trade_success', 'done', '已完成', '交易成功')")
			case "closed", "cancelled", "canceled":
				conds = append(conds, "LOWER(o.status) IN ('closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭')")
			case "pending_pay", "unpaid", "pending_payment":
				conds = append(conds, "LOWER(o.status) IN ('pending_pay', 'pending_payment', 'unpaid', '待付款')")
			default:
				conds = append(conds, "LOWER(o.status) = LOWER(?)")
				qArgs = append(qArgs, status)
			}
		}
		if channel != "" && !strings.EqualFold(channel, "all") {
			conds = append(conds, "LOWER(COALESCE(NULLIF(o.channel, ''), 'xianyu')) = LOWER(?)")
			qArgs = append(qArgs, channel)
		}
		qArgs = append(qArgs, limit)

		rows, err := rdb.QueryContext(ctx, `
			SELECT o.id, o.order_no, COALESCE(NULLIF(o.channel, ''), 'xianyu'), o.item_title, o.amount, o.status
			FROM orders o
			LEFT JOIN fulfillments f ON f.order_id = o.id
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY o.id DESC
			LIMIT ?
		`, qArgs...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id int64
			var ono, ch, title, st string
			var amt float64
			if rows.Scan(&id, &ono, &ch, &title, &amt, &st) == nil {
				out = append(out, map[string]any{"id": id, "order_no": ono, "channel": ch, "item_title": title, "amount_cny": amt, "status": st})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"orders": out}, nil

	case "fulfill_order":
		oid := argInt64(args, "order_id", 0)
		dryRun := argBool(args, "dry_run", true)
		if dryRun {
			return map[string]any{"ok": true, "dry_run": true, "order_id": oid, "message": "试运行预览（未执行发货）"}, nil
		}
		if h.FulfillSvc == nil {
			return nil, fmt.Errorf("发货服务未初始化")
		}
		rec, err := h.FulfillSvc.Fulfill(ctx, oid, fulfillment.FulfillOptions{
			ForceRetry:     argBool(args, "force_retry", false),
			BypassSwitches: true,
			Actor:          "admin",
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "order_id": oid, "status": rec.Status}, nil

	case "list_listings":
		rows, err := rdb.QueryContext(ctx, `SELECT id, account_id, title, price, status, is_preset FROM listings ORDER BY id DESC LIMIT 100`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id, accID int64
			var title, st string
			var price float64
			var preset bool
			if rows.Scan(&id, &accID, &title, &price, &st, &preset) == nil {
				out = append(out, map[string]any{"id": id, "account_id": accID, "title": title, "price_cny": price, "status": st, "is_preset": preset})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"listings": out}, nil

	case "manage_listing":
		return h.handleMCPManageListing(ctx, rdb, args)

	case "manage_inventory":
		act := argStr(args, "action")
		pid := argInt64(args, "product_id", 0)
		nowStr := db.FormatUTCTime(db.NowUTC())
		if act == "import" {
			if pid <= 0 {
				return nil, fmt.Errorf("product_id is required for import")
			}
			rawLines, _ := args["lines"].([]any)
			existingHashes := make(map[string]struct{})
			if eRows, eErr := h.Store.DB.QueryContext(ctx, `SELECT content, COALESCE(content_hash, '') FROM inventory_items WHERE product_id = ?`, pid); eErr == nil {
				for eRows.Next() {
					var c, ch string
					if eRows.Scan(&c, &ch) == nil {
						ch = strings.TrimSpace(ch)
						if ch == "" && strings.TrimSpace(c) != "" {
							sum := sha256.Sum256([]byte(strings.TrimSpace(c)))
							ch = hex.EncodeToString(sum[:])
						}
						if ch != "" {
							existingHashes[ch] = struct{}{}
						}
					}
				}
				_ = eRows.Close()
			}
			added := 0
			skipped := 0
			for _, l := range rawLines {
				line := strings.TrimSpace(fmt.Sprint(l))
				if line == "" {
					continue
				}
				sum := sha256.Sum256([]byte(line))
				hash := hex.EncodeToString(sum[:])
				if _, dup := existingHashes[hash]; dup {
					skipped++
					continue
				}
				existingHashes[hash] = struct{}{}
				if _, err := h.Store.DB.ExecContext(ctx, `
					INSERT INTO inventory_items (product_id, content, content_hash, status, order_no, created_at)
					VALUES (?, ?, ?, 'available', '', ?)
				`, pid, line, hash, nowStr); err != nil {
					return nil, err
				}
				added++
			}
			if added > 0 {
				channels.TriggerAsyncProductSync(h.Store, h.NotifySvc, []int64{pid}, "inventory", mcpChannelSyncOpts...)
			}
			return map[string]any{"ok": true, "added": added, "skipped_duplicates": skipped}, nil
		}
		var avail int
		if err := rdb.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE (? = 0 OR product_id = ?)
			  AND COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available'
			  AND consumed_at IS NULL
			  AND `+db.StockUnexpiredCond,
			pid, pid, nowStr,
		).Scan(&avail); err != nil {
			return nil, err
		}
		return map[string]any{"available": avail}, nil

	case "manage_rules":
		act := argStr(args, "action")
		switch act {
		case "create":
			nowStr := db.FormatUTCTime(db.NowUTC())
			kw := argStr(args, "keyword")
			res, err := h.Store.DB.ExecContext(ctx, `INSERT INTO reply_rules (name, keyword, match_type, reply_text, enabled, created_at, updated_at) VALUES (?, ?, 'contains', ?, 1, ?, ?)`, kw, kw, argStr(args, "reply_text"), nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id}, nil
		case "delete":
			id := argInt64(args, "rule_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM reply_rules WHERE id = ?`, id)
			return map[string]any{"ok": err == nil}, err
		default:
			rows, err := rdb.QueryContext(ctx, `SELECT id, keyword, reply_text, enabled FROM reply_rules ORDER BY id DESC`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []map[string]any{}
			for rows.Next() {
				var id int64
				var kw, rt string
				var en bool
				if rows.Scan(&id, &kw, &rt, &en) == nil {
					out = append(out, map[string]any{"id": id, "keyword": kw, "reply_text": rt, "enabled": en})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"rules": out}, nil
		}

	case "list_conversations":
		return h.handleMCPListConversations(ctx, rdb, args)

	case "list_messages":
		return h.handleMCPListMessages(ctx, rdb, args)

	case "send_message":
		if argBool(args, "dry_run", true) {
			return map[string]any{"ok": true, "dry_run": true, "message": "消息试运行预览"}, nil
		}
		if h.ConnMgr == nil {
			return nil, fmt.Errorf("IM 连接管理器未启动")
		}
		err := h.ConnMgr.SendText(ctx, argInt64(args, "account_id", 0), argStr(args, "conversation_id"), argStr(args, "receiver_id"), argStr(args, "content"))
		return map[string]any{"ok": err == nil}, err

	case "market_search":
		kw := argStr(args, "keyword")
		var cookie string
		if err := rdb.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != '' LIMIT 1`).Scan(&cookie); err != nil || strings.TrimSpace(cookie) == "" {
			return nil, fmt.Errorf("未配置可用闲鱼账号 Cookie")
		}
		if opened, decErr := h.Store.OpenCookie(cookie); decErr != nil {
			return nil, fmt.Errorf("解密闲鱼账号 Cookie 失败: %w", decErr)
		} else {
			cookie = opened
		}
		items, ref, err := xianyu.SearchMarketItems(ctx, cookie, kw, 1, 20, nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"keyword": kw, "count": len(items), "median_price_cny": ref.MedianPriceCNY, "suggested_price_cny": ref.SuggestedPriceCNY, "items": items}, nil

	case "scan_compliance":
		res, err := compliance.ScanContentWithStore(ctx, h.Store, argStr(args, "title"), argStr(args, "description"))
		if err != nil {
			res = compliance.ScanContent(argStr(args, "title"), argStr(args, "description"))
		}
		return res, nil

	case "order_evidence_pack":
		oid := argInt64(args, "order_id", 0)
		return fulfillment.BuildEvidencePack(ctx, h.Store, oid)

	case "profit_analytics":
		days := int(argInt64(args, "days", 30))
		fx := argFloat(args, "fx", 7.25)
		return analytics.ComputeProfit(ctx, h.Store, days, fx)

	case "manage_channels":
		act := argStr(args, "action")
		switch act {
		case "create":
			nowStr := db.FormatUTCTime(db.NowUTC())
			sealedSecret, err := h.Store.SealSecret(argStr(args, "secret"))
			if err != nil {
				return nil, err
			}
			sealedAPIKey, err := h.Store.SealSecret(argStr(args, "api_key"))
			if err != nil {
				return nil, err
			}
			res, err := h.Store.DB.ExecContext(ctx, `
				INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json, created_at, updated_at)
				VALUES (?, ?, ?, 1, ?, ?, '{}', ?, ?)
			`, argStr(args, "code"), argStr(args, "name"), argStr(args, "kind"), sealedSecret, sealedAPIKey, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id}, nil
		case "delete":
			id := argInt64(args, "channel_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM channel_configs WHERE id = ?`, id)
			return map[string]any{"ok": err == nil}, err
		default:
			rows, err := rdb.QueryContext(ctx, `SELECT id, code, name, kind, enabled FROM channel_configs ORDER BY id ASC`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []map[string]any{}
			for rows.Next() {
				var id int64
				var code, cname, kind string
				var en bool
				if rows.Scan(&id, &code, &cname, &kind, &en) == nil {
					out = append(out, map[string]any{"id": id, "code": code, "name": cname, "kind": kind, "enabled": en})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"channels": out}, nil
		}

	case "manage_redeem_codes":
		act := argStr(args, "action")
		switch act {
		case "generate":
			pid := argInt64(args, "product_id", 0)
			cnt := int(argInt64(args, "count", 5))
			price := argFloat(args, "price_cny", 0)
			ch := argStr(args, "channel")
			var exp *time.Time
			if d := int(argInt64(args, "expires_in_days", 0)); d > 0 {
				t := db.NowUTC().Add(time.Duration(d) * 24 * time.Hour)
				exp = &t
			}
			batchID, codes, err := channels.GenerateRedeemCodes(ctx, h.Store, pid, cnt, price, ch, exp)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "batch_id": batchID, "count": len(codes), "codes": codes}, nil
		case "revoke":
			id := argInt64(args, "redeem_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `UPDATE redeem_codes SET status = 'revoked' WHERE id = ?`, id)
			return map[string]any{"ok": err == nil}, err
		default:
			rows, err := rdb.QueryContext(ctx, `SELECT id, code, product_id, batch_id, channel, status FROM redeem_codes ORDER BY id DESC LIMIT 100`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []map[string]any{}
			for rows.Next() {
				var id, pid int64
				var code, batch, ch, st string
				if rows.Scan(&id, &code, &pid, &batch, &ch, &st) == nil {
					out = append(out, map[string]any{"id": id, "code": code, "product_id": pid, "batch_id": batch, "channel": ch, "status": st})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"codes": out}, nil
		}

	case "run_autopilot":
		return h.handleMCPRunAutopilot(ctx, rdb, args)

	case "run_watchdog":
		return h.handleMCPRunWatchdog(ctx, rdb, args)

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (h *Handler) handleMCPManageItem(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	itemID := strings.TrimSpace(argStr(args, "item_id"))
	if itemID == "" {
		return nil, fmt.Errorf("item_id 不能为空")
	}
	switch act {
	case "bind":
		pid := argInt64(args, "product_id", 0)
		var pVal any = pid
		if pid <= 0 {
			pVal = nil
		}
		_, err := h.Store.DB.ExecContext(ctx, `UPDATE platform_items SET product_id = ?, updated_at = ? WHERE item_id = ?`, pVal, db.FormatUTCTime(db.NowUTC()), itemID)
		return map[string]any{"ok": err == nil, "item_id": itemID, "product_id": pVal}, err

	case "shelve", "unshelve", "polish":
		accID := argInt64(args, "account_id", 0)
		if accID <= 0 {
			_ = rdb.QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? ORDER BY id DESC LIMIT 1`, itemID).Scan(&accID)
		}
		if accID <= 0 {
			return nil, fmt.Errorf("未找到商品 %s 对应的闲鱼账号", itemID)
		}
		var cookie string
		if err := rdb.QueryRowContext(ctx, `SELECT COALESCE(cookie, '') FROM accounts WHERE id = ?`, accID).Scan(&cookie); err != nil || strings.TrimSpace(cookie) == "" {
			return nil, fmt.Errorf("账号 #%d 缺少可用 Cookie，无法执行 %s", accID, act)
		}
		if opened, decErr := h.Store.OpenCookie(cookie); decErr != nil {
			return nil, fmt.Errorf("解密账号 #%d Cookie 失败: %w", accID, decErr)
		} else {
			cookie = opened
		}
		if h.RiskGuard != nil {
			if err := h.RiskGuard.EnforceAccountRateLimit(ctx, accID, 0); err != nil {
				return nil, err
			}
		}
		mtopOpts := h.mtopOpts(accID)
		var res *xianyu.ItemMutationResult
		switch act {
		case "shelve":
			res = xianyu.ShelveItem(ctx, cookie, itemID, mtopOpts)
		case "unshelve":
			res = xianyu.UnshelveItem(ctx, cookie, itemID, mtopOpts)
		case "polish":
			res = xianyu.PolishItem(ctx, cookie, itemID, mtopOpts)
		}
		if h.RiskGuard != nil && res != nil {
			h.RiskGuard.InspectPlatformResultForRisk(ctx, h.Store, accID, map[string]any{
				"success": res.Success,
				"message": res.Message,
				"raw":     res.Raw,
			})
		}
		if res == nil || !res.Success {
			msg := "闲鱼接口执行失败"
			if res != nil && strings.TrimSpace(res.Message) != "" {
				msg = res.Message
			}
			return nil, fmt.Errorf("%s", msg)
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		if act == "shelve" {
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'online', updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, itemID, accID)
		} else if act == "unshelve" {
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'offline', updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, itemID, accID)
		}
		return map[string]any{"ok": true, "action": act, "item_id": itemID, "message": res.Message}, nil

	case "edit":
		_ = db.EnsurePhase2Migrations(ctx, h.Store.DB)
		_ = db.EnsureAutopilotMigrations(ctx, h.Store.DB)

		accID := argInt64(args, "account_id", 0)
		if accID <= 0 {
			_ = rdb.QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? ORDER BY id DESC LIMIT 1`, itemID).Scan(&accID)
		}
		if accID <= 0 {
			return nil, fmt.Errorf("未找到商品 %s 对应的闲鱼账号", itemID)
		}

		var (
			pricePtr *float64
			qtyPtr   *int
			titlePtr *string
			descPtr  *string
		)
		diff := map[string]any{}

		if v, ok := args["price_cny"]; ok && v != nil {
			f, okF := suppliers.ToFloat(v)
			if !okF || f <= 0 {
				return nil, fmt.Errorf("price_cny 必须大于 0")
			}
			pricePtr = &f
			diff["price_cny"] = f
		}
		if v, ok := args["quantity"]; ok && v != nil {
			f, okF := suppliers.ToFloat(v)
			if !okF || int(f) < 0 {
				return nil, fmt.Errorf("quantity 不能为负数")
			}
			q := int(f)
			qtyPtr = &q
			diff["quantity"] = q
		}
		if v, ok := args["title"]; ok && v != nil {
			t := strings.TrimSpace(fmt.Sprint(v))
			if t == "" {
				return nil, fmt.Errorf("title 不能为空")
			}
			titlePtr = &t
			diff["title"] = t
		}
		if v, ok := args["description"]; ok && v != nil {
			d := strings.TrimSpace(fmt.Sprint(v))
			descPtr = &d
			diff["description"] = d
		}

		rawImages, hasImages, imgArgErr := argStringSlice(args, "image_paths")
		if imgArgErr != nil {
			return nil, imgArgErr
		}
		var validatedImages []string
		if hasImages {
			validatedImages = make([]string, 0, len(rawImages))
			for _, rawImg := range rawImages {
				cleanPath, vErr := validateItemImagePath(ctx, rawImg, h.staticRoot())
				if vErr != nil {
					return nil, vErr
				}
				validatedImages = append(validatedImages, cleanPath)
			}
			diff["image_paths"] = validatedImages
		}

		if len(diff) == 0 {
			return nil, fmt.Errorf("edit 至少需要提供一个修改字段（price_cny / quantity / title / description / image_paths）")
		}

		if titlePtr != nil || descPtr != nil {
			scanTitle := ""
			scanDesc := ""
			_ = rdb.QueryRowContext(ctx, `SELECT COALESCE(title, ''), COALESCE(description, '') FROM platform_items WHERE item_id = ? AND account_id = ? LIMIT 1`, itemID, accID).Scan(&scanTitle, &scanDesc)
			if titlePtr != nil {
				scanTitle = *titlePtr
			}
			if descPtr != nil {
				scanDesc = *descPtr
			}
			scanRes, sErr := compliance.ScanContentWithStore(ctx, h.Store, scanTitle, scanDesc)
			if sErr != nil {
				scanRes = compliance.ScanContent(scanTitle, scanDesc)
			}
			if scanRes.Verdict == compliance.VerdictBlock {
				terms := make([]string, 0, len(scanRes.Hits))
				for _, hit := range scanRes.Hits {
					if t := strings.TrimSpace(hit.Term); t != "" {
						terms = append(terms, t)
					}
				}
				return nil, fmt.Errorf("文案触发合规拦截（%s），已拒绝修改", strings.Join(terms, ", "))
			}
		}

		cooldownDays := h.coreEditCooldownDays(ctx)
		isCoreEdit := pricePtr != nil || titlePtr != nil || descPtr != nil
		var existingCoreEdit sql.NullString
		_ = rdb.QueryRowContext(ctx, `SELECT last_core_edit_at FROM platform_items WHERE item_id = ? AND account_id = ? LIMIT 1`, itemID, accID).Scan(&existingCoreEdit)
		lastEditPtr, daysLeft := computeCooldownDaysLeft(existingCoreEdit.String, cooldownDays)

		dryRun := argBool(args, "dry_run", true)
		force := argBool(args, "force", false)
		if !dryRun && isCoreEdit && !force && daysLeft > 0 {
			return nil, fmt.Errorf("COOLDOWN_ACTIVE: 该商品距上次核心修改不足 %d 天（冷却剩余 %d 天），如需强制修改请传 force=true", cooldownDays, daysLeft)
		}

		if dryRun {
			return map[string]any{
				"ok":                 true,
				"dry_run":            true,
				"item_id":            itemID,
				"account_id":         accID,
				"diff":               diff,
				"last_core_edit_at":  lastEditPtr,
				"cooldown_days_left": daysLeft,
				"message":            "试运行预览（未提交修改到闲鱼）",
			}, nil
		}

		if hasImages {
			aiCfg := h.loadAIConfig(ctx)
			ocrFallback := compliance.ImageOCRFallbackAI{
				BaseURL:    aiCfg.BaseURL,
				APIKey:     aiCfg.APIKey,
				Model:      aiCfg.Model,
				ProxyURL:   aiCfg.ProxyURL,
				HTTPClient: mcpOCRHTTPClient,
			}
			if ocrFallback.HTTPClient == nil {
				ocrFallback.HTTPClient = aiCfg.HTTPClient
			}
			ocrCfg := compliance.LoadImageOCRConfig(ctx, h.Store, ocrFallback)
			if ocrCfg.Enabled {
				if !ocrCfg.IsConfigured() {
					return nil, fmt.Errorf("主图 OCR 合规拦截：已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口")
				}
				for _, imgPath := range validatedImages {
					ocrRes, ocrErr := mcpScanImageFileOrURLWithOCRFn(ctx, h.Store, ocrCfg, h.staticRoot(), imgPath)
					if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
						reason := strings.TrimSpace(ocrRes.Reason)
						if reason == "" && ocrErr != nil {
							reason = ocrErr.Error()
						}
						if reason == "" {
							reason = "未通过主图 OCR 合规扫描"
						}
						return nil, fmt.Errorf("主图 OCR 合规拦截：%s", reason)
					}
				}
			}
		}

		var cookie string
		if err := rdb.QueryRowContext(ctx, `SELECT COALESCE(cookie, '') FROM accounts WHERE id = ?`, accID).Scan(&cookie); err != nil || strings.TrimSpace(cookie) == "" {
			return nil, fmt.Errorf("账号 #%d 缺少可用 Cookie，无法执行 edit", accID)
		}
		if opened, decErr := h.Store.OpenCookie(cookie); decErr != nil {
			return nil, fmt.Errorf("解密账号 #%d Cookie 失败: %w", accID, decErr)
		} else {
			cookie = opened
		}

		if h.RiskGuard != nil {
			if err := h.RiskGuard.EnforceAccountRateLimit(ctx, accID, 0); err != nil {
				return nil, err
			}
		}

		res := xianyu.EditOnlineItem(ctx, cookie, itemID, &xianyu.ItemEditParams{
			PriceCNY:    pricePtr,
			Quantity:    qtyPtr,
			Title:       titlePtr,
			Description: descPtr,
			ImagePaths:  validatedImages,
			StaticRoot:  h.staticRoot(),
		}, h.mtopOpts(accID))

		if h.RiskGuard != nil && res != nil {
			h.RiskGuard.InspectPlatformResultForRisk(ctx, h.Store, accID, map[string]any{
				"success": res.Success,
				"message": res.Message,
				"raw":     res.Raw,
			})
		}
		if res == nil || !res.Success {
			msg := "闲鱼接口编辑失败"
			if res != nil && strings.TrimSpace(res.Message) != "" {
				msg = res.Message
			}
			return nil, fmt.Errorf("%s", msg)
		}

		nowEditStr := db.FormatUTCTime(db.NowUTC())
		sets := []string{"updated_at = ?"}
		uArgs := []any{nowEditStr}
		if isCoreEdit {
			sets = append(sets, "last_core_edit_at = ?")
			uArgs = append(uArgs, nowEditStr)
		}
		if pricePtr != nil {
			sets = append(sets, "price_cny = ?")
			uArgs = append(uArgs, *pricePtr)
			if *pricePtr > 0 && *pricePtr < 900 {
				sets = append(sets, "oos_protected = 0", "pre_oos_price_cny = NULL", "oos_protected_at = NULL")
			}
		}
		if qtyPtr != nil {
			sets = append(sets, "quantity = ?")
			uArgs = append(uArgs, *qtyPtr)
		}
		if titlePtr != nil {
			sets = append(sets, "title = ?")
			uArgs = append(uArgs, *titlePtr)
		}
		if descPtr != nil {
			sets = append(sets, "description = ?")
			uArgs = append(uArgs, *descPtr)
		}
		if len(res.UploadedImageURLs) > 0 {
			if imgB, jErr := json.Marshal(res.UploadedImageURLs); jErr == nil {
				sets = append(sets, "image_urls_json = ?")
				uArgs = append(uArgs, string(imgB))
			}
		}
		uArgs = append(uArgs, itemID, accID)
		_, _ = h.Store.DB.ExecContext(ctx, "UPDATE platform_items SET "+strings.Join(sets, ", ")+" WHERE item_id = ? AND account_id = ?", uArgs...)

		if pricePtr != nil && *pricePtr > 0 {
			_, _ = h.Store.DB.ExecContext(ctx, `
				UPDATE products
				SET price_ref_cost_cny = upstream_cost_cny
				WHERE id = (SELECT product_id FROM platform_items WHERE item_id = ? AND account_id = ?)
				  AND upstream_cost_cny IS NOT NULL
			`, itemID, accID)
		}
		_ = h.Store.LogAudit(ctx, "mcp", "item.edit", fmt.Sprintf("编辑线上商品 %s (account=%d)", itemID, accID))

		respCoreEditPtr := lastEditPtr
		respDaysLeft := daysLeft
		if isCoreEdit {
			respCoreEditPtr = &nowEditStr
			respDaysLeft = cooldownDays
		}
		return map[string]any{
			"ok":                 true,
			"dry_run":            false,
			"item_id":            itemID,
			"account_id":         accID,
			"diff":               diff,
			"last_core_edit_at":  respCoreEditPtr,
			"cooldown_days_left": respDaysLeft,
			"message":            res.Message,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的 manage_item 操作: %q（仅支持 bind/shelve/unshelve/polish/edit）", act)
	}
}

func (h *Handler) handleMCPManageListing(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	switch act {
	case "approve":
		id := argInt64(args, "listing_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("listing_id 不能为空")
		}
		res, err := h.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'approved', updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), id)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("草稿不存在")
		}
		return map[string]any{"ok": true, "id": id, "status": "approved"}, nil

	case "delete":
		id := argInt64(args, "listing_id", 0)
		_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM listings WHERE id = ?`, id)
		return map[string]any{"ok": err == nil, "id": id}, err

	case "publish":
		id := argInt64(args, "listing_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("listing_id 不能为空")
		}
		var (
			lAccID       int64
			prodID       sql.NullInt64
			title        string
			desc         string
			price        float64
			quantity     int
			categoryID   string
			categoryName string
			addrJSON     string
			imgJSON      string
			videoPath    sql.NullString
			status       string
			isPreset     bool
		)
		err := rdb.QueryRowContext(ctx, `
			SELECT account_id, product_id, title, description, price, quantity,
			       category_id, category_name, address_json, image_paths, video_path, status, is_preset
			FROM listings WHERE id = ?
		`, id).Scan(
			&lAccID, &prodID, &title, &desc, &price, &quantity,
			&categoryID, &categoryName, &addrJSON, &imgJSON, &videoPath, &status, &isPreset,
		)
		if err != nil {
			return nil, fmt.Errorf("草稿不存在")
		}

		targetAccID := lAccID
		if overrideAcc := argInt64(args, "account_id", 0); overrideAcc > 0 {
			targetAccID = overrideAcc
		}
		if targetAccID <= 0 {
			return nil, fmt.Errorf("account_id 不能为空")
		}

		var sellerType, rawCookie string
		if err := rdb.QueryRowContext(ctx, `SELECT COALESCE(seller_type, 'personal'), COALESCE(cookie, '') FROM accounts WHERE id = ?`, targetAccID).Scan(&sellerType, &rawCookie); err != nil {
			return nil, fmt.Errorf("账号 #%d 不存在", targetAccID)
		}

		effectiveQty := quantity
		if effectiveQty <= 0 {
			effectiveQty = 1
		}
		qtyAdjusted := false
		if sellerType != "fish_shop" && effectiveQty > 1 {
			effectiveQty = 1
			qtyAdjusted = true
		}

		dryRun := argBool(args, "dry_run", true)
		allowDuplicate := argBool(args, "allow_duplicate", false)
		isPresetTemplate := isPreset || status == "preset"

		if isPresetTemplate && !allowDuplicate {
			var dupItemID string
			_ = rdb.QueryRowContext(ctx, `
				SELECT item_id FROM platform_items
				WHERE account_id = ? AND status IN ('online', 'auditing') AND TRIM(title) = ?
				LIMIT 1
			`, targetAccID, strings.TrimSpace(title)).Scan(&dupItemID)
			if dupItemID != "" {
				return map[string]any{
					"ok":               false,
					"dry_run":          dryRun,
					"preset_id":        id,
					"account_id":       targetAccID,
					"status":           "duplicate",
					"platform_item_id": dupItemID,
					"message":          fmt.Sprintf("该账号已有同名在售/审核中宝贝（ID: %s），如需重复铺货请传 allow_duplicate=true", dupItemID),
				}, nil
			}
		}

		var addrMap map[string]any
		_ = json.Unmarshal([]byte(addrJSON), &addrMap)
		if addrMap == nil {
			addrMap = map[string]any{}
		}
		var imagePaths []string
		_ = json.Unmarshal([]byte(imgJSON), &imagePaths)
		if imagePaths == nil {
			imagePaths = []string{}
		} else if len(imagePaths) > 0 {
			validated := make([]string, 0, len(imagePaths))
			for _, rawImg := range imagePaths {
				cleanPath, vErr := validateItemImagePath(ctx, rawImg, h.staticRoot())
				if vErr != nil {
					return nil, vErr
				}
				validated = append(validated, cleanPath)
			}
			imagePaths = validated
		}

		preview := map[string]any{
			"listing_id":         id,
			"account_id":         targetAccID,
			"title":              title,
			"price_cny":          price,
			"quantity":           quantity,
			"effective_quantity": effectiveQty,
			"quantity_adjusted":  qtyAdjusted,
			"category_id":        categoryID,
			"images":             imagePaths,
		}
		if dryRun {
			dryMsg := "发布试运行预览成功（未提交到闲鱼）"
			if qtyAdjusted {
				dryMsg = "发布试运行预览成功（当前为闲鱼个人号，正式上架将自动按库存 1 件提交）"
			}
			return map[string]any{
				"ok":                 true,
				"dry_run":            true,
				"preset_id":          id,
				"account_id":         targetAccID,
				"status":             "dry_run",
				"effective_quantity": effectiveQty,
				"quantity_adjusted":  qtyAdjusted,
				"preview":            preview,
				"message":            dryMsg,
			}, nil
		}

		aiCfg := h.loadAIConfig(ctx)
		ocrFallback := compliance.ImageOCRFallbackAI{
			BaseURL:    aiCfg.BaseURL,
			APIKey:     aiCfg.APIKey,
			Model:      aiCfg.Model,
			ProxyURL:   aiCfg.ProxyURL,
			HTTPClient: mcpOCRHTTPClient,
		}
		if ocrFallback.HTTPClient == nil {
			ocrFallback.HTTPClient = aiCfg.HTTPClient
		}
		ocrCfg := compliance.LoadImageOCRConfig(ctx, h.Store, ocrFallback)
		if ocrCfg.Enabled {
			if !ocrCfg.IsConfigured() {
				return nil, fmt.Errorf("主图 OCR 合规拦截：已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口")
			}
			for _, imgPath := range imagePaths {
				ocrRes, ocrErr := mcpScanImageFileOrURLWithOCRFn(ctx, h.Store, ocrCfg, h.staticRoot(), imgPath)
				if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
					reason := strings.TrimSpace(ocrRes.Reason)
					if reason == "" && ocrErr != nil {
						reason = ocrErr.Error()
					}
					if reason == "" {
						reason = "未通过主图 OCR 合规扫描"
					}
					return nil, fmt.Errorf("主图 OCR 合规拦截：%s", reason)
				}
			}
		}

		if strings.TrimSpace(rawCookie) == "" {
			return nil, fmt.Errorf("账号 #%d 缺少可用 Cookie", targetAccID)
		}
		cookie, decErr := h.Store.OpenCookie(rawCookie)
		if decErr != nil {
			return nil, fmt.Errorf("解密账号 #%d Cookie 失败: %w", targetAccID, decErr)
		}
		if h.RiskGuard != nil {
			if err := h.RiskGuard.EnforceAccountRateLimit(ctx, targetAccID, 0); err != nil {
				return nil, err
			}
		}

		var videos []xianyu.VideoUploadInput
		if videoPath.Valid && strings.TrimSpace(videoPath.String) != "" {
			videos = append(videos, xianyu.VideoUploadInput{Path: strings.TrimSpace(videoPath.String)})
		}
		pubRes := xianyu.PublishItem(ctx, cookie, xianyu.PublishInput{
			Title:        title,
			Description:  desc,
			PriceCNY:     price,
			Quantity:     quantity,
			CategoryID:   categoryID,
			CategoryName: categoryName,
			Address:      addrMap,
			ImagePaths:   imagePaths,
			Videos:       videos,
			StaticRoot:   h.staticRoot(),
		}, h.mtopOpts(targetAccID))

		if h.RiskGuard != nil && pubRes != nil {
			h.RiskGuard.InspectPlatformResultForRisk(ctx, h.Store, targetAccID, map[string]any{
				"success":         pubRes.Success,
				"message":         pubRes.Message,
				"account_invalid": pubRes.AccountInvalid,
			})
		}

		finalQty := effectiveQty
		finalQtyAdjusted := qtyAdjusted
		if pubRes != nil {
			if pubRes.EffectiveQuantity > 0 {
				finalQty = pubRes.EffectiveQuantity
			}
			finalQtyAdjusted = pubRes.QuantityAdjusted || qtyAdjusted
		}

		nowStr := db.FormatUTCTime(db.NowUTC())
		var prodVal any
		if prodID.Valid {
			prodVal = prodID.Int64
		}
		var videoVal any
		if videoPath.Valid {
			videoVal = videoPath.String
		}

		resultListingID := id
		if isPresetTemplate {
			childStatus := "published"
			childItemID := ""
			var childPublishedAt any = nowStr
			childErr := ""
			if pubRes == nil || !pubRes.Success {
				childStatus = "failed"
				childPublishedAt = nil
				if pubRes != nil {
					childErr = pubRes.Message
				} else {
					childErr = "发布失败"
				}
			} else {
				childItemID = pubRes.ItemID
			}
			if insRes, insErr := h.Store.DB.ExecContext(ctx, `
				INSERT INTO listings (
					product_id, account_id, item_id, title, description, price, quantity,
					category_id, category_name, address_json, image_paths, video_path,
					shipping_method, status, is_preset, source_listing_id, published_at,
					last_error, version, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'none', ?, 0, ?, ?, ?, 1, ?, ?)
			`, prodVal, targetAccID, childItemID, title, desc, price, finalQty,
				categoryID, categoryName, addrJSON, imgJSON, videoVal,
				childStatus, id, childPublishedAt, childErr, nowStr, nowStr,
			); insErr == nil {
				if newID, idErr := insRes.LastInsertId(); idErr == nil && newID > 0 {
					resultListingID = newID
				}
			}
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'preset', last_error = '', updated_at = ? WHERE id = ?`, nowStr, id)
		} else if pubRes == nil || !pubRes.Success {
			errMsg := "发布失败"
			if pubRes != nil && strings.TrimSpace(pubRes.Message) != "" {
				errMsg = pubRes.Message
			}
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ?`, errMsg, nowStr, id)
		} else {
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'published', item_id = ?, quantity = ?, published_at = ?, last_error = '', updated_at = ? WHERE id = ?`, pubRes.ItemID, finalQty, nowStr, nowStr, id)
		}

		if pubRes == nil || !pubRes.Success {
			msg := "闲鱼接口发布失败"
			if pubRes != nil && strings.TrimSpace(pubRes.Message) != "" {
				msg = pubRes.Message
			}
			return nil, fmt.Errorf("%s", msg)
		}

		if pubRes.ItemID != "" {
			vURL := ""
			if videoPath.Valid {
				vURL = strings.TrimSpace(videoPath.String)
			}
			_, _ = h.Store.DB.ExecContext(ctx, `
				INSERT INTO platform_items (
					account_id, product_id, item_id, title, description, price_cny, quantity,
					status, category_id, image_urls_json, video_url, want_count, view_count,
					relisted_item_id, synced_at, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, 'online', ?, ?, ?, 0, 0, '', ?, ?, ?)
				ON CONFLICT(account_id, item_id) DO UPDATE SET
					product_id = COALESCE(excluded.product_id, platform_items.product_id),
					title = excluded.title,
					price_cny = excluded.price_cny,
					quantity = excluded.quantity,
					status = 'online',
					updated_at = excluded.updated_at
			`, targetAccID, prodVal, pubRes.ItemID, title, desc, price, finalQty,
				categoryID, imgJSON, vURL, nowStr, nowStr, nowStr,
			)
		}

		_ = h.Store.LogAudit(ctx, "mcp", "listing.publish", fmt.Sprintf("发布商品 %s -> %s", title, pubRes.ItemID))

		pubMsg := strings.TrimSpace(pubRes.Message)
		if pubMsg == "" {
			pubMsg = "发布成功"
		}
		return map[string]any{
			"ok":                 true,
			"dry_run":            false,
			"preset_id":          id,
			"listing_id":         resultListingID,
			"account_id":         targetAccID,
			"status":             "published",
			"platform_item_id":   pubRes.ItemID,
			"effective_quantity": finalQty,
			"quantity_adjusted":  finalQtyAdjusted,
			"message":            pubMsg,
		}, nil

	default:
		var prodVal any
		if pid := argInt64(args, "product_id", 0); pid > 0 {
			prodVal = pid
		}
		qty := int(argInt64(args, "quantity", 1))
		if qty <= 0 {
			qty = 1
		}
		imgPaths, hasImages, imgErr := argStringSlice(args, "image_paths")
		if imgErr != nil {
			return nil, imgErr
		}
		imgJSON := "[]"
		if hasImages && len(imgPaths) > 0 {
			validated := make([]string, 0, len(imgPaths))
			for _, rawImg := range imgPaths {
				cleanPath, vErr := validateItemImagePath(ctx, rawImg, h.staticRoot())
				if vErr != nil {
					return nil, vErr
				}
				validated = append(validated, cleanPath)
			}
			if b, jErr := json.Marshal(validated); jErr == nil {
				imgJSON = string(b)
			}
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		res, err := h.Store.DB.ExecContext(ctx, `
			INSERT INTO listings (product_id, account_id, title, description, price, quantity, category_id, image_paths, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'draft', ?, ?)
		`, prodVal, argInt64(args, "account_id", 0), argStr(args, "title"), argStr(args, "description"), argFloat(args, "price_cny", 0), qty, argStr(args, "category_id"), imgJSON, nowStr, nowStr)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		return map[string]any{"ok": true, "id": id, "status": "draft"}, nil
	}
}

func validateDeliveryMode(mode string) error {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "stock", "text", "supplier", "webhook":
		return nil
	default:
		return fmt.Errorf("delivery_mode 必须为 stock / text / supplier / webhook")
	}
}

func validateOOSStrategy(st string) error {
	switch strings.TrimSpace(st) {
	case "", "price_hike", "downshelf", "alert_only":
		return nil
	default:
		return fmt.Errorf("oos_strategy 必须为 price_hike / downshelf / alert_only 或空")
	}
}

func (h *Handler) handleMCPManageProduct(ctx context.Context, args map[string]any) (any, error) {
	if err := db.EnsureStockOpsMigrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsurePhase2Migrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureAutopilotMigrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureP2Migrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}

	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	switch act {
	case "delete":
		id := argInt64(args, "product_id", 0)
		_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM products WHERE id = ?`, id)
		return map[string]any{"ok": err == nil}, err

	case "update":
		id := argInt64(args, "product_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("product_id 不能为空")
		}
		if v, ok := args["delivery_mode"]; ok && v != nil {
			if err := validateDeliveryMode(fmt.Sprint(v)); err != nil {
				return nil, err
			}
		}
		if v, ok := args["oos_strategy"]; ok && v != nil {
			if err := validateOOSStrategy(fmt.Sprint(v)); err != nil {
				return nil, err
			}
		}
		if v, ok := args["webhook_url"]; ok && v != nil {
			wu := strings.TrimSpace(fmt.Sprint(v))
			if wu != "" {
				if _, err := security.AssertURLAllowed(ctx, wu, false); err != nil {
					return nil, err
				}
			}
		}

		sets := []string{"updated_at = ?"}
		qArgs := []any{db.FormatUTCTime(db.NowUTC())}
		strFields := map[string]string{
			"sku_code":               "sku_code",
			"name":                   "name",
			"description":            "description",
			"delivery_mode":          "delivery_mode",
			"delivery_template":      "delivery_template",
			"faq_guide":              "faq_guide",
			"upstream_sku":           "upstream_sku",
			"warranty_type":          "warranty_type",
			"webhook_url":            "webhook_url",
			"webhook_method":         "webhook_method",
			"webhook_body_template":  "webhook_body_template",
			"webhook_response_field": "webhook_response_field",
		}
		for k, col := range strFields {
			if v, ok := args[k]; ok && v != nil {
				sets = append(sets, col+" = ?")
				qArgs = append(qArgs, fmt.Sprint(v))
			}
		}
		if v, ok := args["delivery_method"]; ok && v != nil {
			sets = append(sets, "delivery_method = ?")
			qArgs = append(qArgs, db.NormalizeDeliveryMethod(fmt.Sprint(v)))
		}
		if v, ok := args["oos_strategy"]; ok && v != nil {
			sets = append(sets, "oos_strategy = ?")
			qArgs = append(qArgs, strings.TrimSpace(fmt.Sprint(v)))
		}
		for _, k := range []string{"default_price_cny", "min_price_cny", "min_profit_cny", "oos_hike_price_cny"} {
			if v, ok := args[k]; ok && v != nil {
				if f, okF := suppliers.ToFloat(v); okF {
					if (k == "min_price_cny" || k == "oos_hike_price_cny") && f < 0 {
						f = 0
					}
					sets = append(sets, k+" = ?")
					qArgs = append(qArgs, f)
				}
			}
		}
		if v, ok := args["max_cost_cny"]; ok {
			if v == nil {
				sets = append(sets, "max_cost_cny = NULL")
			} else if f, okF := suppliers.ToFloat(v); okF {
				sets = append(sets, "max_cost_cny = ?")
				qArgs = append(qArgs, f)
			}
		}
		if _, hasPrice := args["default_price_cny"]; hasPrice {
			sets = append(sets, "price_ref_cost_cny = upstream_cost_cny")
		} else if _, hasMaxCost := args["max_cost_cny"]; hasMaxCost {
			sets = append(sets, "price_ref_cost_cny = upstream_cost_cny")
		}
		if v, ok := args["supplier_id"]; ok {
			if v == nil {
				sets = append(sets, "supplier_id = NULL")
			} else if f, okF := suppliers.ToFloat(v); okF {
				if int64(f) <= 0 {
					sets = append(sets, "supplier_id = NULL")
				} else {
					sets = append(sets, "supplier_id = ?")
					qArgs = append(qArgs, int64(f))
				}
			}
		}
		if v, ok := args["webhook_timeout_sec"]; ok && v != nil {
			if f, okF := suppliers.ToFloat(v); okF && int(f) > 0 {
				sets = append(sets, "webhook_timeout_sec = ?")
				qArgs = append(qArgs, int(f))
			}
		}
		for _, k := range []string{"margin_guard", "auto_downshelf_on_oos", "active"} {
			if v, ok := args[k]; ok && v != nil {
				if b, okB := v.(bool); okB {
					val := 0
					if b {
						val = 1
					}
					sets = append(sets, k+" = ?")
					qArgs = append(qArgs, val)
				}
			}
		}
		jsonFields := map[string]string{
			"title_keywords":  "title_keywords_json",
			"webhook_headers": "webhook_headers_json",
			"supplier_params": "supplier_params_json",
		}
		for k, col := range jsonFields {
			if v, ok := args[k]; ok && v != nil {
				b, _ := json.Marshal(v)
				sets = append(sets, col+" = ?")
				qArgs = append(qArgs, string(b))
			}
		}

		qArgs = append(qArgs, id)
		res, err := h.Store.DB.ExecContext(ctx, "UPDATE products SET "+strings.Join(sets, ", ")+" WHERE id = ?", qArgs...)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("商品 #%d 不存在", id)
		}
		_, hasSupID := args["supplier_id"]
		_, hasUpSKU := args["upstream_sku"]
		_, hasSupParams := args["supplier_params"]
		_, hasWarranty := args["warranty_type"]
		_, hasDelivMethod := args["delivery_method"]
		if hasSupID || hasUpSKU || hasSupParams || hasWarranty || hasDelivMethod {
			if bErr := h.Store.EnsurePrimaryBindingFromProduct(ctx, id); bErr != nil {
				slog.Warn("mcp manage_product ensure primary binding failed", "product_id", id, "error", bErr)
			}
		}
		_, hasPrice := args["default_price_cny"]
		_, hasActive := args["active"]
		_, hasDelivMode := args["delivery_mode"]
		if hasPrice || hasActive || hasDelivMode {
			channels.TriggerAsyncProductSync(h.Store, h.NotifySvc, []int64{id}, "product_update", mcpChannelSyncOpts...)
		}
		return map[string]any{"ok": true, "id": id}, nil

	default: // create
		sku := argStr(args, "sku_code")
		pname := argStr(args, "name")
		if sku == "" || pname == "" {
			return nil, fmt.Errorf("sku_code 和 name 不能为空")
		}
		mode := strings.ToLower(strings.TrimSpace(argStr(args, "delivery_mode")))
		if mode == "" {
			mode = "stock"
		}
		if err := validateDeliveryMode(mode); err != nil {
			return nil, err
		}
		oosStrategy := strings.TrimSpace(argStr(args, "oos_strategy"))
		if err := validateOOSStrategy(oosStrategy); err != nil {
			return nil, err
		}
		webhookURL := strings.TrimSpace(argStr(args, "webhook_url"))
		if webhookURL != "" {
			if _, err := security.AssertURLAllowed(ctx, webhookURL, false); err != nil {
				return nil, err
			}
		}
		webhookMethod := argStr(args, "webhook_method")
		if webhookMethod == "" {
			webhookMethod = "POST"
		}
		webhookRespField := argStr(args, "webhook_response_field")
		if webhookRespField == "" {
			webhookRespField = "content"
		}
		webhookTimeout := int(argInt64(args, "webhook_timeout_sec", 15))
		if webhookTimeout <= 0 {
			webhookTimeout = 15
		}
		warrantyType := argStr(args, "warranty_type")
		if warrantyType == "" {
			warrantyType = "first_login"
		}
		minPrice := argFloat(args, "min_price_cny", 0)
		if minPrice < 0 {
			minPrice = 0
		}
		oosHike := argFloat(args, "oos_hike_price_cny", 0)
		if oosHike < 0 {
			oosHike = 0
		}

		kwJSON := "[]"
		if v, ok := args["title_keywords"]; ok && v != nil {
			if b, jErr := json.Marshal(v); jErr == nil {
				kwJSON = string(b)
			}
		}
		whHeadersJSON := "{}"
		if v, ok := args["webhook_headers"]; ok && v != nil {
			if b, jErr := json.Marshal(v); jErr == nil {
				whHeadersJSON = string(b)
			}
		}
		supParamsJSON := "{}"
		if v, ok := args["supplier_params"]; ok && v != nil {
			if b, jErr := json.Marshal(v); jErr == nil {
				supParamsJSON = string(b)
			}
		}

		var supIDVal any
		if sid := argInt64(args, "supplier_id", 0); sid > 0 {
			supIDVal = sid
		}
		var maxCostVal any
		if v, ok := args["max_cost_cny"]; ok && v != nil {
			if f, okF := suppliers.ToFloat(v); okF {
				maxCostVal = f
			}
		}

		boolInt := func(key string, def bool) int {
			if argBool(args, key, def) {
				return 1
			}
			return 0
		}

		nowStr := db.FormatUTCTime(db.NowUTC())
		deliveryMethod := db.NormalizeDeliveryMethod(argStr(args, "delivery_method"))
		res, err := h.Store.DB.ExecContext(ctx, `
			INSERT INTO products (
				sku_code, name, description, default_price_cny, min_price_cny, delivery_mode, delivery_method, delivery_template,
				faq_guide, title_keywords_json, image_paths, webhook_url, webhook_method, webhook_headers_json,
				webhook_body_template, webhook_response_field, webhook_timeout_sec,
				supplier_id, upstream_sku, supplier_params_json, margin_guard, min_profit_cny, max_cost_cny,
				warranty_type, auto_downshelf_on_oos, oos_strategy, oos_hike_price_cny, active, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '[]', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, sku, pname, argStr(args, "description"), argFloat(args, "default_price_cny", 0), minPrice,
			mode, deliveryMethod, argStr(args, "delivery_template"), argStr(args, "faq_guide"), kwJSON,
			webhookURL, webhookMethod, whHeadersJSON, argStr(args, "webhook_body_template"), webhookRespField, webhookTimeout,
			supIDVal, argStr(args, "upstream_sku"), supParamsJSON, boolInt("margin_guard", true), argFloat(args, "min_profit_cny", 0), maxCostVal,
			warrantyType, boolInt("auto_downshelf_on_oos", true), oosStrategy, oosHike, boolInt("active", true), nowStr, nowStr,
		)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		if sid := argInt64(args, "supplier_id", 0); sid > 0 && strings.TrimSpace(argStr(args, "upstream_sku")) != "" {
			if bErr := h.Store.EnsurePrimaryBindingFromProduct(ctx, id); bErr != nil {
				slog.Warn("mcp manage_product create ensure primary binding failed", "product_id", id, "error", bErr)
			}
		}
		return map[string]any{"ok": true, "id": id, "sku_code": sku}, nil
	}
}

var (
	mcpOCRHTTPClient               *http.Client
	mcpScanImageFileOrURLWithOCRFn = compliance.ScanImageFileOrURLWithOCR
	mcpChannelSyncOpts             []channels.OutboundSyncOptions
)

func (h *Handler) handleMCPManageProductBindings(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	if err := db.EnsureP2Migrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	productID := argInt64(args, "product_id", 0)
	if productID <= 0 {
		return nil, fmt.Errorf("product_id 不能为空")
	}
	var prodExists int
	if err := rdb.QueryRowContext(ctx, `SELECT 1 FROM products WHERE id = ?`, productID).Scan(&prodExists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("商品 #%d 不存在", productID)
		}
		return nil, err
	}

	switch act {
	case "list":
		bindings, err := h.Store.ListProductSupplierBindings(ctx, productID)
		if err != nil {
			return nil, err
		}
		supNames := make(map[int64]map[string]any)
		if len(bindings) > 0 {
			rows, qErr := rdb.QueryContext(ctx, `SELECT id, name, adapter, enabled FROM suppliers`)
			if qErr == nil {
				for rows.Next() {
					var id int64
					var sname, adp string
					var en bool
					if rows.Scan(&id, &sname, &adp, &en) == nil {
						supNames[id] = map[string]any{"name": sname, "adapter": adp, "enabled": en}
					}
				}
				_ = rows.Close()
			}
		}
		out := make([]map[string]any, 0, len(bindings))
		for _, b := range bindings {
			entry := map[string]any{
				"id":              b.ID,
				"product_id":      b.ProductID,
				"supplier_id":     b.SupplierID,
				"upstream_sku":    b.UpstreamSKU,
				"supplier_params": parseJSONPreserveMap(b.SupplierParamsJSON),
				"priority":        b.Priority,
				"warranty_tier":   b.WarrantyTier,
				"delivery_method": b.DeliveryMethod,
				"enabled":         b.Enabled,
				"verified":        b.Verified,
				"last_cost_cny":   b.LastCostCNY,
				"last_stock":      b.LastStock,
				"last_error":      b.LastError,
			}
			if info, ok := supNames[b.SupplierID]; ok {
				entry["supplier_name"] = info["name"]
				entry["supplier_adapter"] = info["adapter"]
				entry["supplier_enabled"] = info["enabled"]
			}
			out = append(out, entry)
		}
		return map[string]any{"ok": true, "product_id": productID, "bindings": out, "count": len(out)}, nil

	case "create":
		supplierID := argInt64(args, "supplier_id", 0)
		if supplierID <= 0 {
			return nil, fmt.Errorf("supplier_id 不能为空")
		}
		var supExists int
		if err := rdb.QueryRowContext(ctx, `SELECT 1 FROM suppliers WHERE id = ?`, supplierID).Scan(&supExists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("供货商 #%d 不存在", supplierID)
			}
			return nil, err
		}
		upstreamSKU := argStr(args, "upstream_sku")
		if upstreamSKU == "" {
			return nil, fmt.Errorf("upstream_sku 不能为空")
		}
		var warrantyTier string
		if v, exists := args["warranty_tier"]; exists && v != nil {
			wt, ok := db.NormalizeWarrantyTier(fmt.Sprint(v))
			if !ok {
				return nil, fmt.Errorf("无效的 warranty_tier: %q", fmt.Sprint(v))
			}
			warrantyTier = wt
		}
		var deliveryMethod string
		if v, exists := args["delivery_method"]; exists && v != nil {
			dm := db.NormalizeDeliveryMethod(fmt.Sprint(v))
			if dm == "" {
				return nil, fmt.Errorf("delivery_method 不能为空")
			}
			deliveryMethod = dm
		}
		priority := int(argInt64(args, "priority", 100))
		if priority <= 0 {
			priority = 100
		}
		paramsJSON := "{}"
		if v, exists := args["supplier_params"]; exists && v != nil {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("supplier_params 格式无效: %w", err)
			}
			paramsJSON = string(b)
		}
		created, err := h.Store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
			ProductID:          productID,
			SupplierID:         supplierID,
			UpstreamSKU:        upstreamSKU,
			SupplierParamsJSON: paramsJSON,
			Priority:           priority,
			WarrantyTier:       warrantyTier,
			DeliveryMethod:     deliveryMethod,
			Enabled:            argBool(args, "enabled", true),
			Verified:           argBool(args, "verified", false),
		})
		if err != nil {
			return nil, err
		}
		if syncErr := h.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
			return nil, syncErr
		}
		return map[string]any{"ok": true, "binding": created}, nil

	case "update":
		bindingID := argInt64(args, "binding_id", 0)
		if bindingID <= 0 {
			return nil, fmt.Errorf("binding_id 不能为空")
		}
		existing, err := h.Store.GetProductSupplierBinding(ctx, bindingID)
		if err != nil || existing.ProductID != productID {
			return nil, fmt.Errorf("货源绑定 #%d 不存在", bindingID)
		}
		var patch db.ProductSupplierBindingPatch
		if v, ok := args["supplier_id"]; ok && v != nil {
			sid := argInt64(args, "supplier_id", 0)
			if sid <= 0 {
				return nil, fmt.Errorf("supplier_id 必须为正整数")
			}
			patch.SupplierID = &sid
		}
		if v, ok := args["upstream_sku"]; ok && v != nil {
			sku := strings.TrimSpace(fmt.Sprint(v))
			if sku == "" {
				return nil, fmt.Errorf("upstream_sku 不能为空")
			}
			patch.UpstreamSKU = &sku
		}
		if v, ok := args["priority"]; ok && v != nil {
			p := int(argInt64(args, "priority", 0))
			if p <= 0 {
				return nil, fmt.Errorf("priority 必须大于 0")
			}
			patch.Priority = &p
		}
		if v, ok := args["warranty_tier"]; ok && v != nil {
			wt, okWT := db.NormalizeWarrantyTier(fmt.Sprint(v))
			if !okWT {
				return nil, fmt.Errorf("无效的 warranty_tier: %q", fmt.Sprint(v))
			}
			patch.WarrantyTier = &wt
		}
		if v, ok := args["delivery_method"]; ok && v != nil {
			dm := db.NormalizeDeliveryMethod(fmt.Sprint(v))
			if dm == "" {
				return nil, fmt.Errorf("delivery_method 不能为空")
			}
			patch.DeliveryMethod = &dm
		}
		if v, ok := args["enabled"]; ok && v != nil {
			if b, okB := v.(bool); okB {
				patch.Enabled = &b
			}
		}
		if v, ok := args["verified"]; ok && v != nil {
			if b, okB := v.(bool); okB {
				patch.Verified = &b
			}
		}
		if v, ok := args["supplier_params"]; ok {
			if v == nil {
				empty := "{}"
				patch.SupplierParamsJSON = &empty
			} else {
				b, mErr := json.Marshal(v)
				if mErr != nil {
					return nil, fmt.Errorf("supplier_params 格式无效: %w", mErr)
				}
				s := string(b)
				patch.SupplierParamsJSON = &s
			}
		}
		updated, err := h.Store.UpdateProductSupplierBinding(ctx, bindingID, patch)
		if err != nil {
			return nil, err
		}
		if syncErr := h.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
			return nil, syncErr
		}
		return map[string]any{"ok": true, "binding": updated}, nil

	case "delete":
		bindingID := argInt64(args, "binding_id", 0)
		if bindingID <= 0 {
			return nil, fmt.Errorf("binding_id 不能为空")
		}
		existing, err := h.Store.GetProductSupplierBinding(ctx, bindingID)
		if err != nil || existing.ProductID != productID {
			return nil, fmt.Errorf("货源绑定 #%d 不存在", bindingID)
		}
		if err := h.Store.DeleteProductSupplierBinding(ctx, bindingID); err != nil {
			return nil, err
		}
		if syncErr := h.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
			return nil, syncErr
		}
		return map[string]any{"ok": true, "deleted_id": bindingID}, nil

	case "verify":
		bindingID := argInt64(args, "binding_id", 0)
		if bindingID <= 0 {
			return nil, fmt.Errorf("binding_id 不能为空")
		}
		binding, err := h.Store.GetProductSupplierBinding(ctx, bindingID)
		if err != nil || binding.ProductID != productID {
			return nil, fmt.Errorf("货源绑定 #%d 不存在", bindingID)
		}
		warnings := []string{}
		sup, supErr := suppliers.LoadDecryptedSupplier(ctx, h.Store, binding.SupplierID)
		if supErr != nil {
			falseVal := false
			msg := fmt.Sprintf("加载供货商失败: %v", supErr)
			_ = h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, db.NowUTC(), msg, &falseVal)
			reloaded, _ := h.Store.GetProductSupplierBinding(ctx, binding.ID)
			return map[string]any{"ok": false, "binding": reloaded, "upstream": nil, "compatibility_warnings": warnings, "error": msg}, nil
		}
		adp, adpErr := suppliers.BuildAdapter(sup, h.SupplierOpts...)
		if adpErr != nil {
			falseVal := false
			msg := adpErr.Error()
			_ = h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, db.NowUTC(), msg, &falseVal)
			reloaded, _ := h.Store.GetProductSupplierBinding(ctx, binding.ID)
			return map[string]any{"ok": false, "binding": reloaded, "upstream": nil, "compatibility_warnings": warnings, "error": msg}, nil
		}
		up, getErr := adp.GetProduct(ctx, binding.UpstreamSKU)
		nowUTC := db.NowUTC()
		if getErr != nil {
			falseVal := false
			msg := getErr.Error()
			_ = h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, nowUTC, msg, &falseVal)
			_ = h.Store.SyncPrimaryBindingToProduct(ctx, productID)
			reloaded, _ := h.Store.GetProductSupplierBinding(ctx, binding.ID)
			return map[string]any{"ok": false, "binding": reloaded, "upstream": nil, "compatibility_warnings": warnings, "error": msg}, nil
		}

		var unitCostPtr *float64
		if up != nil && up.PriceCNY != nil {
			uc := suppliers.Round2(*up.PriceCNY)
			unitCostPtr = &uc
		}
		var stockPtr *int
		if up != nil {
			if up.Stock != nil {
				sv := *up.Stock
				stockPtr = &sv
			} else if up.InStock != nil && !*up.InStock {
				zero := 0
				stockPtr = &zero
			}
		}
		if up == nil {
			falseVal := false
			msg := "上游商品不存在或已下架"
			_ = h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, msg, &falseVal)
			_ = h.Store.SyncPrimaryBindingToProduct(ctx, productID)
			reloaded, _ := h.Store.GetProductSupplierBinding(ctx, binding.ID)
			return map[string]any{"ok": false, "binding": reloaded, "upstream": nil, "compatibility_warnings": warnings, "error": msg}, nil
		}

		params := suppliers.ParseJSONMap(binding.SupplierParamsJSON)
		hasEmail := strings.TrimSpace(suppliers.ContentToText(params["email"])) != ""
		if !hasEmail {
			if emails, okEmails := params["emails"].([]any); okEmails && len(emails) > 0 {
				hasEmail = true
			}
		}
		dm := db.NormalizeDeliveryMethod(binding.DeliveryMethod)
		if up != nil && up.RequiresEmail && dm != "email" && dm != "email_activation" && !hasEmail {
			falseVal := false
			msg := fmt.Sprintf("上游商品需要买家邮箱开通，与绑定发货方式(%s)冲突且未配置默认邮箱参数", binding.DeliveryMethod)
			warnings = append(warnings, msg)
			_ = h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, msg, &falseVal)
			_ = h.Store.SyncPrimaryBindingToProduct(ctx, productID)
			reloaded, _ := h.Store.GetProductSupplierBinding(ctx, binding.ID)
			return map[string]any{"ok": false, "binding": reloaded, "upstream": up, "compatibility_warnings": warnings, "error": msg}, nil
		}

		if up != nil && up.InStock != nil && !*up.InStock {
			warnings = append(warnings, "上游当前缺货（仍允许作为备选绑定）")
		}
		trueVal := true
		if uErr := h.Store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, "", &trueVal); uErr != nil {
			return nil, uErr
		}
		if syncErr := h.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
			return nil, syncErr
		}
		reloaded, rErr := h.Store.GetProductSupplierBinding(ctx, binding.ID)
		if rErr != nil {
			return nil, rErr
		}
		return map[string]any{"ok": true, "binding": reloaded, "upstream": up, "compatibility_warnings": warnings}, nil

	default:
		return nil, fmt.Errorf("不支持的 manage_product_bindings 操作: %q", act)
	}
}

func parseSupplierConfigArg(args map[string]any) (map[string]any, bool, error) {
	if rawCfg, ok := args["config"]; ok && rawCfg != nil {
		m, okM := rawCfg.(map[string]any)
		if !okM {
			return nil, true, fmt.Errorf("config 必须为 JSON 对象")
		}
		return m, true, nil
	}
	if rawJSON, ok := args["config_json"]; ok && rawJSON != nil {
		switch x := rawJSON.(type) {
		case map[string]any:
			return x, true, nil
		case string:
			trimmed := strings.TrimSpace(x)
			if trimmed == "" {
				return map[string]any{}, true, nil
			}
			var m map[string]any
			if err := xianyu.UnmarshalJSONPreserveInts([]byte(trimmed), &m); err != nil {
				return nil, true, fmt.Errorf("config_json 格式无效: %w", err)
			}
			if m == nil {
				m = map[string]any{}
			}
			return m, true, nil
		default:
			return nil, true, fmt.Errorf("config_json 必须为 JSON 字符串或对象")
		}
	}
	return nil, false, nil
}

func isSupplierURLKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "url", "feed_url", "base_url", "webhook_url", "callback_url", "endpoint":
		return true
	default:
		return false
	}
}

func validateNestedConfigURLs(ctx context.Context, prefix string, val any) error {
	switch x := val.(type) {
	case map[string]any:
		for k, v := range x {
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			if s, ok := v.(string); ok && isSupplierURLKey(k) && strings.TrimSpace(s) != "" {
				if _, err := security.AssertURLAllowed(ctx, strings.TrimSpace(s), false); err != nil {
					return fmt.Errorf("%s 被拒绝: %w", path, err)
				}
				continue
			}
			if err := validateNestedConfigURLs(ctx, path, v); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := validateNestedConfigURLs(ctx, prefix, item); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateSupplierConfigURLs(ctx context.Context, baseURL string, cfg map[string]any) error {
	if strings.TrimSpace(baseURL) != "" {
		if _, err := security.AssertURLAllowed(ctx, strings.TrimSpace(baseURL), false); err != nil {
			return err
		}
	}
	if cfg != nil {
		if err := validateNestedConfigURLs(ctx, "", cfg); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) loadMCPSupplierRow(ctx context.Context, id int64) (*db.Supplier, error) {
	var (
		sup     db.Supplier
		lastBal sql.NullFloat64
		lastChk sql.NullString
	)
	err := h.Store.Reader().QueryRowContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled,
		       last_status, last_error, last_balance, balance_currency, last_checked_at
		FROM suppliers WHERE id = ?
	`, id).Scan(
		&sup.ID, &sup.Name, &sup.Adapter, &sup.BaseURL, &sup.APIKey, &sup.ConfigJSON, &sup.Enabled,
		&sup.LastStatus, &sup.LastError, &lastBal, &sup.BalanceCurrency, &lastChk,
	)
	if err != nil {
		return nil, err
	}
	if sup.APIKey, err = h.Store.OpenSecret(sup.APIKey); err != nil {
		return nil, fmt.Errorf("解密供货商 #%d api_key 失败: %w", id, err)
	}
	if sup.ConfigJSON, err = h.Store.OpenSupplierConfig(sup.ConfigJSON); err != nil {
		return nil, fmt.Errorf("解密供货商 #%d config_json 失败: %w", id, err)
	}
	if lastBal.Valid {
		v := lastBal.Float64
		sup.LastBalance = &v
	}
	sup.LastCheckedAt, _ = db.ParseNullUTCTime(lastChk)
	return &sup, nil
}

func (h *Handler) handleMCPManageSupplier(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	switch act {
	case "create":
		name := strings.TrimSpace(argStr(args, "name"))
		if name == "" {
			return nil, fmt.Errorf("供货商名称不能为空")
		}
		adapter := strings.TrimSpace(argStr(args, "adapter"))
		if adapter == "" {
			adapter = "generic_http"
		}
		baseURL := strings.TrimSpace(argStr(args, "base_url"))
		cfgMap, hasCfg, cfgErr := parseSupplierConfigArg(args)
		if cfgErr != nil {
			return nil, cfgErr
		}
		if err := validateSupplierConfigURLs(ctx, baseURL, cfgMap); err != nil {
			return nil, err
		}
		cfgJSON := "{}"
		if hasCfg {
			b, err := json.Marshal(cfgMap)
			if err != nil {
				return nil, fmt.Errorf("序列化 config 失败: %w", err)
			}
			cfgJSON = string(b)
		}
		apiKey := strings.TrimSpace(argStr(args, "api_key"))
		if isRedactedPlaceholder(apiKey) {
			apiKey = ""
		}
		sealedKey, err := h.Store.SealSecret(apiKey)
		if err != nil {
			return nil, err
		}
		sealedCfg, err := h.Store.SealSupplierConfig(cfgJSON)
		if err != nil {
			return nil, err
		}
		enabled := 1
		if !argBool(args, "enabled", true) {
			enabled = 0
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		res, err := h.Store.DB.ExecContext(ctx, `
			INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, last_status, last_error, balance_currency, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 'unknown', '', 'USD', ?, ?)
		`, name, adapter, baseURL, sealedKey, sealedCfg, enabled, nowStr, nowStr)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		return map[string]any{"ok": true, "id": id}, nil

	case "update":
		id := argInt64(args, "supplier_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("supplier_id 不能为空")
		}
		existing, err := h.loadMCPSupplierRow(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("供货商 #%d 不存在", id)
		}

		newCfg, hasCfg, cfgErr := parseSupplierConfigArg(args)
		if cfgErr != nil {
			return nil, cfgErr
		}
		baseURL := ""
		if v, ok := args["base_url"]; ok && v != nil {
			baseURL = strings.TrimSpace(fmt.Sprint(v))
		}
		if err := validateSupplierConfigURLs(ctx, baseURL, newCfg); err != nil {
			return nil, err
		}

		sets := []string{"updated_at = ?"}
		qArgs := []any{db.FormatUTCTime(db.NowUTC())}
		if v, ok := args["name"]; ok && v != nil {
			sets = append(sets, "name = ?")
			qArgs = append(qArgs, strings.TrimSpace(fmt.Sprint(v)))
		}
		if v, ok := args["adapter"]; ok && v != nil {
			sets = append(sets, "adapter = ?")
			qArgs = append(qArgs, strings.TrimSpace(fmt.Sprint(v)))
		}
		if v, ok := args["base_url"]; ok && v != nil {
			sets = append(sets, "base_url = ?")
			qArgs = append(qArgs, baseURL)
		}
		if v, ok := args["api_key"]; ok && v != nil {
			trimmedKey := strings.TrimSpace(fmt.Sprint(v))
			if trimmedKey != "" && !isRedactedPlaceholder(trimmedKey) {
				sealedKey, sealErr := h.Store.SealSecret(trimmedKey)
				if sealErr != nil {
					return nil, sealErr
				}
				sets = append(sets, "api_key = ?")
				qArgs = append(qArgs, sealedKey)
			}
		}
		if hasCfg {
			oldCfg := suppliers.ParseJSONMap(existing.ConfigJSON)
			mergedCfg := security.MergeConfig(oldCfg, newCfg)
			b, err := json.Marshal(mergedCfg)
			if err != nil {
				return nil, fmt.Errorf("序列化 config 失败: %w", err)
			}
			sealedCfg, sealErr := h.Store.SealSupplierConfig(string(b))
			if sealErr != nil {
				return nil, sealErr
			}
			sets = append(sets, "config_json = ?")
			qArgs = append(qArgs, sealedCfg)
		}
		if v, ok := args["enabled"]; ok && v != nil {
			if b, okB := v.(bool); okB {
				en := 0
				if b {
					en = 1
				}
				sets = append(sets, "enabled = ?")
				qArgs = append(qArgs, en)
			}
		}
		qArgs = append(qArgs, id)
		res, err := h.Store.DB.ExecContext(ctx, "UPDATE suppliers SET "+strings.Join(sets, ", ")+" WHERE id = ?", qArgs...)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("供货商 #%d 不存在", id)
		}
		return map[string]any{"ok": true, "id": id}, nil

	case "delete":
		id := argInt64(args, "supplier_id", 0)
		_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM suppliers WHERE id = ?`, id)
		return map[string]any{"ok": err == nil}, err

	case "catalog":
		id := argInt64(args, "supplier_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("supplier_id 不能为空")
		}
		sup, err := h.loadMCPSupplierRow(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("供货商 #%d 不存在", id)
		}
		adp, err := suppliers.BuildAdapter(sup, h.SupplierOpts...)
		if err != nil {
			return nil, err
		}
		if !adp.Capabilities().Catalog {
			return map[string]any{
				"ok":            false,
				"supported":     false,
				"supplier_id":   sup.ID,
				"supplier_name": sup.Name,
				"items":         []types.UpstreamProduct{},
				"error":         "该供货商未配置商品目录接口 (catalog.path)",
			}, nil
		}
		prods, err := adp.ListProducts(ctx)
		if err != nil {
			return nil, err
		}
		qLower := strings.ToLower(strings.TrimSpace(argStr(args, "query")))
		limit := int(argInt64(args, "limit", 50))
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		filtered := make([]types.UpstreamProduct, 0, len(prods))
		for _, p := range prods {
			if qLower != "" {
				if !strings.Contains(strings.ToLower(p.Name), qLower) &&
					!strings.Contains(strings.ToLower(p.SKU), qLower) &&
					!strings.Contains(strings.ToLower(p.DeliveryType), qLower) &&
					!strings.Contains(strings.ToLower(p.Description), qLower) &&
					!strings.Contains(strings.ToLower(p.Category), qLower) {
					continue
				}
			}
			filtered = append(filtered, p)
			if len(filtered) >= limit {
				break
			}
		}
		return map[string]any{
			"ok":            true,
			"supported":     true,
			"supplier_id":   sup.ID,
			"supplier_name": sup.Name,
			"total":         len(filtered),
			"total_all":     len(prods),
			"items":         filtered,
		}, nil

	case "test":
		id := argInt64(args, "supplier_id", 0)
		if id <= 0 {
			return nil, fmt.Errorf("supplier_id 不能为空")
		}
		sup, err := h.loadMCPSupplierRow(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("供货商 #%d 不存在", id)
		}
		adp, err := suppliers.BuildAdapter(sup, h.SupplierOpts...)
		if err != nil {
			return nil, err
		}
		bal, err := adp.Test(ctx)
		nowStr := db.FormatUTCTime(db.NowUTC())
		if err != nil {
			_, _ = h.Store.DB.ExecContext(ctx, `UPDATE suppliers SET last_status = 'error', last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?`, err.Error(), nowStr, nowStr, id)
			return map[string]any{"ok": false, "supplier_id": id, "error": err.Error()}, nil
		}
		status := "ok"
		if !bal.OK {
			status = "error"
		}
		_, _ = h.Store.DB.ExecContext(ctx, `
			UPDATE suppliers SET last_status = ?, last_error = ?, last_balance = ?, balance_currency = ?, last_checked_at = ?, updated_at = ? WHERE id = ?
		`, status, bal.Error, bal.Amount, bal.Currency, nowStr, nowStr, id)
		return map[string]any{
			"ok":               bal.OK,
			"supplier_id":      id,
			"amount":           bal.Amount,
			"currency":         bal.Currency,
			"error":            bal.Error,
			"last_status":      status,
			"last_checked_at":  nowStr,
		}, nil

	default: // list
		rows, err := rdb.QueryContext(ctx, `
			SELECT id, name, adapter, base_url, api_key, config_json, enabled,
			       last_status, last_error, last_balance, balance_currency, last_checked_at
			FROM suppliers ORDER BY id ASC
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var (
				id                             int64
				sname, adp, burl, key, cfgJSON string
				st, lastErr, balCurr           string
				en                             bool
				lastBal                        sql.NullFloat64
				lastChk                        sql.NullString
			)
			if rows.Scan(&id, &sname, &adp, &burl, &key, &cfgJSON, &en, &st, &lastErr, &lastBal, &balCurr, &lastChk) != nil {
				continue
			}
			if openedKey, decErr := h.Store.OpenSecret(key); decErr == nil {
				key = openedKey
			}
			if openedCfg, decErr := h.Store.OpenSupplierConfig(cfgJSON); decErr == nil {
				cfgJSON = openedCfg
			} else {
				cfgJSON = "{}"
			}
			entry := map[string]any{
				"id":          id,
				"name":        sname,
				"adapter":     adp,
				"base_url":    burl,
				"enabled":     en,
				"has_key":     strings.TrimSpace(key) != "",
				"config":      security.RedactConfig(suppliers.ParseJSONMap(cfgJSON)),
				"last_status": st,
			}
			if strings.TrimSpace(lastErr) != "" {
				entry["last_error"] = lastErr
			}
			if lastBal.Valid {
				curr := balCurr
				if curr == "" {
					curr = "USD"
				}
				entry["balance"] = map[string]any{
					"amount":     lastBal.Float64,
					"currency":   curr,
					"checked_at": lastChk.String,
				}
			}
			out = append(out, entry)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"suppliers": out}, nil
	}
}

func (h *Handler) handleMCPListConversations(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	if err := db.EnsureAICSMigrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	limit := int(argInt64(args, "limit", 30))
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	offset := int(argInt64(args, "offset", 0))
	if offset < 0 {
		offset = 0
	}

	conds := []string{"1=1"}
	qArgs := []any{}
	if accID := argInt64(args, "account_id", 0); accID > 0 {
		conds = append(conds, "account_id = ?")
		qArgs = append(qArgs, accID)
	}
	if role := argStr(args, "role"); role != "" {
		conds = append(conds, "role = ?")
		qArgs = append(qArgs, role)
	}
	if argBool(args, "unread_only", false) {
		conds = append(conds, "unread_count > 0")
	}
	if q := argStr(args, "q"); q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(buyer_nick LIKE ? OR buyer_id LIKE ? OR item_title LIKE ? OR last_message LIKE ? OR order_no LIKE ?)")
		qArgs = append(qArgs, like, like, like, like, like)
	}

	where := strings.Join(conds, " AND ")
	var total, unreadTotal int
	if err := rdb.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(unread_count), 0) FROM chat_conversations WHERE "+where, qArgs...).Scan(&total, &unreadTotal); err != nil {
		return nil, err
	}

	listArgs := append(append([]any{}, qArgs...), limit, offset)
	rows, err := rdb.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, role, buyer_id, buyer_nick,
		       item_id, item_title, last_message, last_message_at, last_message_direction,
		       unread_count, message_count, order_no, ai_paused_until
		FROM chat_conversations
		WHERE `+where+`
		ORDER BY last_message_at IS NULL, last_message_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, listArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nowUTC := db.NowUTC()
	items := []map[string]any{}
	for rows.Next() {
		var (
			id, aID            int64
			cID, rRole         string
			buyerID, buyerNick string
			itemID, itemTitle  string
			lastMsg            string
			lastMsgAt          sql.NullString
			lastMsgDir         string
			unreadCnt, msgCnt  int
			orderNo            string
			aiPausedUntilRaw   sql.NullString
		)
		if rows.Scan(
			&id, &aID, &cID, &rRole, &buyerID, &buyerNick,
			&itemID, &itemTitle, &lastMsg, &lastMsgAt, &lastMsgDir,
			&unreadCnt, &msgCnt, &orderNo, &aiPausedUntilRaw,
		) != nil {
			continue
		}
		pausedUntil := xianyu.ActivePausedUntilString(aiPausedUntilRaw.String, nowUTC)
		var lastAtPtr *string
		if lastMsgAt.Valid && strings.TrimSpace(lastMsgAt.String) != "" {
			v := lastMsgAt.String
			lastAtPtr = &v
		}
		items = append(items, map[string]any{
			"id":                     id,
			"account_id":             aID,
			"conversation_id":        cID,
			"role":                   rRole,
			"buyer_id":               buyerID,
			"buyer_nick":             buyerNick,
			"item_id":                itemID,
			"item_title":             itemTitle,
			"last_message":           lastMsg,
			"last_message_at":        lastAtPtr,
			"last_message_direction": lastMsgDir,
			"unread_count":           unreadCnt,
			"message_count":          msgCnt,
			"order_no":               orderNo,
			"ai_paused":              pausedUntil != nil,
			"ai_paused_until":        pausedUntil,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"items":        items,
		"total":        total,
		"unread_total": unreadTotal,
		"limit":        limit,
		"offset":       offset,
	}, nil
}

func (h *Handler) handleMCPListMessages(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	convID := argStr(args, "conversation_id")
	if convID == "" {
		return nil, fmt.Errorf("conversation_id 不能为空")
	}
	limit := int(argInt64(args, "limit", 50))
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	conds := []string{"conversation_id = ?"}
	qArgs := []any{convID}
	if accID := argInt64(args, "account_id", 0); accID > 0 {
		conds = append(conds, "account_id = ?")
		qArgs = append(qArgs, accID)
	}
	qArgs = append(qArgs, limit)

	rows, err := rdb.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, sender_id, COALESCE(sender_nick, ''), direction,
		       content, COALESCE(msg_type, 'text'), COALESCE(payload_json, '{}'), COALESCE(source, ''), created_at
		FROM messages
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var (
			id, aID                                           int64
			cID, senderID, senderNick, dir, content, msgType  string
			payloadJSON, source, createdAt                    string
		)
		if rows.Scan(&id, &aID, &cID, &senderID, &senderNick, &dir, &content, &msgType, &payloadJSON, &source, &createdAt) == nil {
			out = append(out, map[string]any{
				"id":              id,
				"account_id":      aID,
				"conversation_id": cID,
				"sender_id":       senderID,
				"sender_nick":     senderNick,
				"direction":       dir,
				"content":         content,
				"msg_type":        msgType,
				"payload":         parseJSONPreserveMap(payloadJSON),
				"auto":            source == "auto",
				"created_at":      createdAt,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"conversation_id": convID,
		"messages":        out,
		"count":           len(out),
	}, nil
}

func (h *Handler) handleMCPRunAutopilot(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	if err := db.EnsureAutopilotMigrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureP2Migrations(ctx, h.Store.DB); err != nil {
		return nil, err
	}
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	limit := int(argInt64(args, "limit", 50))
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	defaultAuto := h.Cfg != nil && h.Cfg.AutomationEnabled

	switch act {
	case "opportunities":
		autoEnabled, _ := h.Store.IsAutomationEnabled(ctx, defaultAuto)
		alCfg, err := h.Store.GetAutolistConfig(ctx)
		if err != nil {
			return nil, err
		}
		growthEnabled, _ := h.Store.IsGrowthAutopilotEnabled(ctx, false)

		conds := []string{"1=1"}
		qArgs := []any{}
		if st := strings.TrimSpace(argStr(args, "status")); st != "" && st != "all" {
			conds = append(conds, "o.status = ?")
			qArgs = append(qArgs, st)
		}
		qArgs = append(qArgs, limit)
		rows, err := rdb.QueryContext(ctx, `
			SELECT o.id, o.supplier_id, o.upstream_sku, o.product_id, o.title, o.category_key, o.category_risk,
			       o.cost_cny, o.suggested_price_cny, o.est_net_profit_cny, o.est_margin_pct, o.score,
			       o.status, o.reject_reason, o.listed_item_id
			FROM opportunity_pool o
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY o.score DESC, o.id DESC
			LIMIT ?
		`, qArgs...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var (
				id, supID                    int64
				prodID                       sql.NullInt64
				sku, title, catKey, catRisk  string
				cost, sugg, profit, margin   float64
				score                        float64
				st, rejReason, listedItemID  string
			)
			if rows.Scan(&id, &supID, &sku, &prodID, &title, &catKey, &catRisk, &cost, &sugg, &profit, &margin, &score, &st, &rejReason, &listedItemID) == nil {
				var pPtr *int64
				if prodID.Valid {
					v := prodID.Int64
					pPtr = &v
				}
				items = append(items, map[string]any{
					"id":                  id,
					"supplier_id":         supID,
					"upstream_sku":        sku,
					"product_id":          pPtr,
					"title":               title,
					"category_key":        catKey,
					"category_risk":       catRisk,
					"cost_cny":            cost,
					"suggested_price_cny": sugg,
					"est_net_profit_cny":  profit,
					"est_margin_pct":      margin,
					"score":               score,
					"status":              st,
					"reject_reason":       rejReason,
					"listed_item_id":      listedItemID,
				})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{
			"automation_enabled":       autoEnabled,
			"autolist_enabled":         alCfg.Enabled,
			"growth_autopilot_enabled": growthEnabled,
			"items":                    items,
			"count":                    len(items),
		}, nil

	case "scan":
		dryRun := argBool(args, "dry_run", true)
		if dryRun {
			var existingPool int
			_ = rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunity_pool`).Scan(&existingPool)

			rows, err := rdb.QueryContext(ctx, `
				SELECT id, name, adapter, base_url, api_key, config_json
				FROM suppliers WHERE enabled = 1 ORDER BY id ASC
			`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()

			catSuppliers := []map[string]any{}
			for rows.Next() {
				var id int64
				var sname, adpName, burl, key, cfgJSON string
				if rows.Scan(&id, &sname, &adpName, &burl, &key, &cfgJSON) != nil {
					continue
				}
				if openedKey, decErr := h.Store.OpenSecret(key); decErr == nil {
					key = openedKey
				}
				if openedCfg, decErr := h.Store.OpenSupplierConfig(cfgJSON); decErr == nil {
					cfgJSON = openedCfg
				} else {
					cfgJSON = "{}"
				}
				adp, adpErr := suppliers.BuildAdapter(&db.Supplier{
					ID: id, Name: sname, Adapter: adpName, BaseURL: burl, APIKey: key, ConfigJSON: cfgJSON, Enabled: true,
				}, h.SupplierOpts...)
				if adpErr == nil && adp.Capabilities().Catalog {
					catSuppliers = append(catSuppliers, map[string]any{
						"id":       id,
						"name":     sname,
						"adapter":  adpName,
						"base_url": burl,
					})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{
				"ok":                true,
				"dry_run":           true,
				"action":            "scan",
				"catalog_suppliers": catSuppliers,
				"existing_pool":     existingPool,
				"message":           "选品扫描试运行预览（未执行拉取与写入）",
			}, nil
		}
		rep, err := autopilot.DiscoverOpportunities(ctx, h.Store, autopilot.DiscoveryOptions{
			SupplierOpts: h.SupplierOpts,
			RiskGuard:    h.RiskGuard,
			NotifySvc:    h.NotifySvc,
			AIConfig:     h.loadAIConfig(ctx),
			StaticRoot:   h.staticRoot(),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dry_run": false, "action": "scan", "report": rep}, nil

	case "autolist_tick":
		dryRun := argBool(args, "dry_run", true)
		if dryRun {
			autoEnabled, _ := h.Store.IsAutomationEnabled(ctx, defaultAuto)
			alCfg, err := h.Store.GetAutolistConfig(ctx)
			if err != nil {
				return nil, err
			}
			var onlineCount, listedToday int
			_ = rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM platform_items WHERE LOWER(status) = 'online'`).Scan(&onlineCount)
			nowCST := db.NowUTC().In(time.FixedZone("CST", 8*3600))
			dayStartUTC := db.FormatUTCTime(time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, time.FixedZone("CST", 8*3600)).UTC())
			_ = rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunity_pool WHERE status IN ('listed', 'probation') AND listed_at IS NOT NULL AND listed_at >= ?`, dayStartUTC).Scan(&listedToday)

			rows, err := rdb.QueryContext(ctx, `
				SELECT id, supplier_id, upstream_sku, title, suggested_price_cny, est_net_profit_cny, score, category_key
				FROM opportunity_pool
				WHERE status = 'candidate' AND in_stock = 1 AND compliance_status = 'pass'
				ORDER BY score DESC, id DESC
				LIMIT ?
			`, min(limit, 20))
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			cands := []map[string]any{}
			for rows.Next() {
				var id, supID int64
				var sku, title, catKey string
				var price, profit, score float64
				if rows.Scan(&id, &supID, &sku, &title, &price, &profit, &score, &catKey) == nil {
					cands = append(cands, map[string]any{
						"id":                  id,
						"supplier_id":         supID,
						"upstream_sku":        sku,
						"title":               title,
						"suggested_price_cny": price,
						"est_net_profit_cny":  profit,
						"score":               score,
						"category_key":        catKey,
					})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{
				"ok":                 true,
				"dry_run":            true,
				"action":             "autolist_tick",
				"automation_enabled": autoEnabled,
				"autolist_enabled":   alCfg.Enabled,
				"online_count":       onlineCount,
				"online_cap":         alCfg.OnlineCap,
				"listed_today":       listedToday,
				"daily_cap":          alCfg.DailyCap,
				"candidates":         cands,
				"message":            "自动扩品试运行预览（未执行上架）",
			}, nil
		}
		rep, err := autopilot.RunAutolistTick(ctx, h.Store, autopilot.AutolistTickOptions{
			DefaultAutomationEnabled: defaultAuto,
			RiskGuard:                h.RiskGuard,
			NotifySvc:                h.NotifySvc,
			AIConfig:                 h.loadAIConfig(ctx),
			StaticRoot:               h.staticRoot(),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dry_run": false, "action": "autolist_tick", "report": rep}, nil

	case "growth_tick":
		dryRun := argBool(args, "dry_run", true)
		aiCfg := h.loadAIConfig(ctx)
		if dryRun {
			autoEnabled, _ := h.Store.IsAutomationEnabled(ctx, defaultAuto)
			growthEnabled, _ := h.Store.IsGrowthAutopilotEnabled(ctx, false)
			cooldownDays := h.coreEditCooldownDays(ctx)
			cutoffUTC := db.FormatUTCTime(db.NowUTC().Add(-time.Duration(cooldownDays) * 24 * time.Hour))

			runningExps, _ := autopilot.ListGrowthExperiments(ctx, h.Store, "running", 20)
			playbooks, _ := autopilot.ListOptimizationPlaybooks(ctx, h.Store, true)

			rows, err := rdb.QueryContext(ctx, `
				SELECT pi.account_id, pi.item_id, pi.title, COALESCE(pi.exposure_count, 0), pi.view_count, pi.want_count, pi.last_core_edit_at
				FROM platform_items pi
				JOIN accounts a ON a.id = pi.account_id
				WHERE LOWER(pi.status) = 'online'
				  AND a.enabled = 1 AND TRIM(a.cookie) != ''
				  AND COALESCE(pi.oos_protected, 0) = 0
				  AND (pi.last_core_edit_at IS NULL OR TRIM(pi.last_core_edit_at) = '' OR pi.last_core_edit_at <= ?)
				  AND NOT EXISTS (
					SELECT 1 FROM growth_experiments ge
					WHERE ge.target_ref = (pi.account_id || ':' || pi.item_id)
					  AND ge.status IN ('proposed', 'running')
				  )
				ORDER BY pi.view_count ASC, pi.id ASC
				LIMIT ?
			`, cutoffUTC, min(limit, 20))
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			cands := []map[string]any{}
			for rows.Next() {
				var accID int64
				var itemID, title string
				var expo, views, wants int
				var lastEdit sql.NullString
				if rows.Scan(&accID, &itemID, &title, &expo, &views, &wants, &lastEdit) == nil {
					cands = append(cands, map[string]any{
						"account_id":     accID,
						"item_id":        itemID,
						"title":          title,
						"exposure_count": expo,
						"view_count":     views,
						"want_count":     wants,
					})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{
				"ok":                       true,
				"dry_run":                  true,
				"action":                   "growth_tick",
				"automation_enabled":       autoEnabled,
				"growth_autopilot_enabled": growthEnabled,
				"running_experiments":      runningExps,
				"active_playbooks_count":   len(playbooks),
				"candidates":               cands,
				"message":                  "数据驱动优化实验试运行预览（未修改线上商品）",
			}, nil
		}
		rep, err := autopilot.RunGrowthExperimentsTick(ctx, h.Store, autopilot.GrowthOptimizerOptions{
			DefaultAutomationEnabled: defaultAuto,
			RiskGuard:                h.RiskGuard,
			NotifySvc:                h.NotifySvc,
			AIConfig:                 aiCfg,
			ImageGenConfig:           autopilot.LoadImageGenConfig(ctx, h.Store, aiCfg),
			StaticRoot:               h.staticRoot(),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dry_run": false, "action": "growth_tick", "report": rep}, nil

	case "zombie_relist_tick":
		dryRun := argBool(args, "dry_run", true)
		if dryRun {
			autoEnabled, _ := h.Store.IsAutomationEnabled(ctx, defaultAuto)
			zombieEnabled := true
			if raw, found, sErr := h.Store.GetSetting(ctx, "auto_zombie_relist_enabled", ""); sErr == nil && found {
				switch strings.ToLower(strings.TrimSpace(raw)) {
				case "0", "false", "no", "off":
					zombieEnabled = false
				}
			}
			cutoffAge := db.FormatUTCTime(db.NowUTC().Add(-7 * 24 * time.Hour))
			rows, err := rdb.QueryContext(ctx, `
				SELECT pi.account_id, pi.item_id, pi.title, COALESCE(pi.relist_round, 0), COALESCE(pi.exposure_count, 0), pi.view_count, pi.want_count, pi.created_at
				FROM platform_items pi
				JOIN accounts a ON a.id = pi.account_id
				WHERE LOWER(pi.status) = 'online'
				  AND a.enabled = 1 AND TRIM(a.cookie) != ''
				  AND COALESCE(pi.oos_protected, 0) = 0
				  AND TRIM(COALESCE(pi.relisted_item_id, '')) = ''
				  AND pi.created_at <= ?
				  AND COALESCE(pi.exposure_count, 0) = 0 AND COALESCE(pi.view_count, 0) = 0 AND COALESCE(pi.want_count, 0) = 0
				ORDER BY pi.created_at ASC
				LIMIT ?
			`, cutoffAge, min(limit, 20))
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			cands := []map[string]any{}
			for rows.Next() {
				var accID int64
				var itemID, title, createdAt string
				var round, expo, views, wants int
				if rows.Scan(&accID, &itemID, &title, &round, &expo, &views, &wants, &createdAt) == nil {
					nextAction := "relist"
					if round >= 2 {
						nextAction = "archive"
					}
					cands = append(cands, map[string]any{
						"account_id":  accID,
						"item_id":     itemID,
						"title":       title,
						"relist_round": round,
						"next_action": nextAction,
						"created_at":  createdAt,
					})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{
				"ok":                         true,
				"dry_run":                    true,
				"action":                     "zombie_relist_tick",
				"automation_enabled":         autoEnabled,
				"auto_zombie_relist_enabled": zombieEnabled,
				"candidates":                 cands,
				"message":                    "7天零曝光僵尸商品自动重发试运行预览（未执行重发或归档）",
			}, nil
		}

		var notifyFn func(ctx context.Context, event, title, markdown string)
		if h.NotifySvc != nil {
			notifyFn = func(nCtx context.Context, event, title, markdown string) {
				c, cancel := context.WithTimeout(context.WithoutCancel(nCtx), 15*time.Second)
				defer cancel()
				h.NotifySvc.Send(c, event, title, markdown, false)
			}
		}
		rep, err := xianyu.RunAutoZombieRelistTick(ctx, h.Store, xianyu.AutoZombieRelistOptions{
			DefaultAutomationEnabled: defaultAuto,
			RiskGuard:                h.RiskGuard,
			NotifyFn:                 notifyFn,
			AIConfig:                 h.loadAIConfig(ctx),
			StaticRoot:               h.staticRoot(),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dry_run": false, "action": "zombie_relist_tick", "report": rep}, nil

	default:
		return nil, fmt.Errorf("不支持的 run_autopilot 操作: %q", act)
	}
}

func (h *Handler) handleMCPRunWatchdog(ctx context.Context, rdb *sql.DB, args map[string]any) (any, error) {
	act := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
	switch act {
	case "status":
		intervalSec := 300
		if raw, found, _ := h.Store.GetSetting(ctx, "watchdog_interval_sec", ""); found {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 60 && n <= 86400 {
				intervalSec = n
			}
		}
		oosStrategy := ""
		if raw, found, _ := h.Store.GetSetting(ctx, "watchdog_oos_strategy", ""); found {
			oosStrategy = strings.TrimSpace(raw)
		}
		rows, err := rdb.QueryContext(ctx, `
			SELECT id, sku_code, name, upstream_sku, upstream_stock, upstream_cost_cny, upstream_checked_at, COALESCE(oos_strategy, '')
			FROM products
			WHERE active = 1 AND LOWER(delivery_mode) = 'supplier' AND supplier_id IS NOT NULL AND TRIM(upstream_sku) != ''
			ORDER BY id ASC
			LIMIT 100
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		prods := []map[string]any{}
		for rows.Next() {
			var (
				id                             int64
				sku, pname, upSKU, prodStrat   string
				upStock                        sql.NullInt64
				upCost                         sql.NullFloat64
				upChecked                      sql.NullString
			)
			if rows.Scan(&id, &sku, &pname, &upSKU, &upStock, &upCost, &upChecked, &prodStrat) == nil {
				item := map[string]any{
					"product_id":   id,
					"sku_code":     sku,
					"name":         pname,
					"upstream_sku": upSKU,
					"oos_strategy": prodStrat,
				}
				if upStock.Valid {
					item["upstream_stock"] = upStock.Int64
				}
				if upCost.Valid {
					item["upstream_cost_cny"] = upCost.Float64
				}
				if upChecked.Valid && strings.TrimSpace(upChecked.String) != "" {
					item["upstream_checked_at"] = upChecked.String
				}
				prods = append(prods, item)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":                  true,
			"watchdog_configured": h.Watchdog != nil,
			"interval_sec":        intervalSec,
			"oos_strategy":        oosStrategy,
			"products":            prods,
		}, nil

	case "run":
		if h.Watchdog == nil {
			return nil, fmt.Errorf("货源巡检器未初始化")
		}
		dryRun := argBool(args, "dry_run", true)
		if dryRun {
			rep, err := h.Watchdog.RunOnceWithOptions(ctx, watchdog.RunOptions{ProbeOnly: true})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"ok":         true,
				"dry_run":    true,
				"probe_only": true,
				"report":     rep,
				"message":    "货源巡检试运行探测完成（仅探测状态，未执行自动改价/下架/推送）",
			}, nil
		}
		defaultAuto := h.Cfg != nil && h.Cfg.AutomationEnabled
		autoEnabled, err := h.Store.IsAutomationEnabled(ctx, defaultAuto)
		if err != nil {
			return nil, fmt.Errorf("读取 automation_enabled 失败: %w", err)
		}
		if !autoEnabled {
			return nil, fmt.Errorf("「24 小时自动发货」总开关已关闭，禁止执行非 dry_run 巡检动作")
		}
		rep, err := h.Watchdog.RunOnce(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":         true,
			"dry_run":    false,
			"probe_only": false,
			"report":     rep,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的 run_watchdog 操作: %q（仅支持 status/run）", act)
	}
}
