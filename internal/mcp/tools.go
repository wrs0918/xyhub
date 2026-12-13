package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/analytics"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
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
		Description: "查询闲鱼在售/审核中/下架商品列表。",
		Annotations: map[string]any{"readOnlyHint": true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account_id": map[string]any{"type": "integer"},
				"status":     map[string]any{"type": "string", "enum": []string{"all", "online", "auditing", "offline", "sold", "draft"}},
				"keyword":    map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "manage_item",
		Description: "操作闲鱼线上商品：shelve / unshelve / polish / bind。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action", "item_id"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string", "enum": []string{"shelve", "unshelve", "polish", "bind"}},
				"item_id":    map[string]any{"type": "string"},
				"account_id": map[string]any{"type": "integer"},
				"product_id": map[string]any{"type": "integer"},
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
		Description: "创建或删除自动发货商品规则（create / delete）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":            map[string]any{"type": "string", "enum": []string{"create", "delete"}},
				"product_id":        map[string]any{"type": "integer"},
				"sku_code":          map[string]any{"type": "string"},
				"name":              map[string]any{"type": "string"},
				"default_price_cny": map[string]any{"type": "number"},
				"delivery_mode":     map[string]any{"type": "string"},
				"delivery_template": map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "manage_supplier",
		Description: "查询或管理上游货源供货商（list / create / delete）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []string{"list", "create", "delete"}},
				"supplier_id": map[string]any{"type": "integer"},
				"name":        map[string]any{"type": "string"},
				"adapter":     map[string]any{"type": "string"},
				"base_url":    map[string]any{"type": "string"},
				"api_key":     map[string]any{"type": "string"},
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
		Description: "触发指定订单的自动发货（支持 dry_run 预览）。",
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
		Description: "管理商品发布草稿（create / approve / delete）。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []string{"create", "approve", "delete"}},
				"listing_id":  map[string]any{"type": "integer"},
				"account_id":  map[string]any{"type": "integer"},
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"price_cny":   map[string]any{"type": "number"},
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
		Name:        "send_message",
		Description: "通过闲鱼站内 IM 向买家发送文本消息（支持 dry_run 预览）。",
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
	// New v2 tools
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
	return strings.TrimSpace(fmt.Sprint(v))
}

func argInt64(args map[string]any, key string, fallback int64) int64 {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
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
			nowStr := db.FormatUTCTime(db.NowUTC())
			sealedCookie, err := h.Store.SealCookie(ck)
			if err != nil {
				return nil, err
			}
			res, err := h.Store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status, created_at, updated_at) VALUES (?, ?, ?, 'personal', 1, 'offline', 'valid', ?, ?)`, accKey, nick, sealedCookie, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id, "account_id": accKey}, nil
		case "delete":
			id := argInt64(args, "account_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
			return map[string]any{"ok": err == nil, "deleted_id": id}, err
		default:
			id := argInt64(args, "account_id", 0)
			enabled := argBool(args, "enabled", true)
			_, err := h.Store.DB.ExecContext(ctx, `UPDATE accounts SET enabled = ?, updated_at = ? WHERE id = ?`, enabled, db.FormatUTCTime(db.NowUTC()), id)
			return map[string]any{"ok": err == nil, "id": id, "enabled": enabled}, err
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
			mtopOpts := &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(h.Store, accID),
			}
			var res *xianyu.ItemMutationResult
			switch act {
			case "shelve":
				res = xianyu.ShelveItem(ctx, cookie, itemID, mtopOpts)
			case "unshelve":
				res = xianyu.UnshelveItem(ctx, cookie, itemID, mtopOpts)
			case "polish":
				res = xianyu.PolishItem(ctx, cookie, itemID, mtopOpts)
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
				_, _ = h.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'on_sale', updated_at = ? WHERE item_id = ?`, nowStr, itemID)
			} else if act == "unshelve" {
				_, _ = h.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'off_shelf', updated_at = ? WHERE item_id = ?`, nowStr, itemID)
			}
			return map[string]any{"ok": true, "action": act, "item_id": itemID, "message": res.Message}, nil
		default:
			return nil, fmt.Errorf("不支持的 manage_item 操作: %q（仅支持 bind/shelve/unshelve/polish）", act)
		}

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
		act := argStr(args, "action")
		if act == "delete" {
			id := argInt64(args, "product_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM products WHERE id = ?`, id)
			return map[string]any{"ok": err == nil}, err
		}
		sku := argStr(args, "sku_code")
		pname := argStr(args, "name")
		mode := argStr(args, "delivery_mode")
		if mode == "" {
			mode = "stock"
		}
		price := argFloat(args, "default_price_cny", 0)
		tmpl := argStr(args, "delivery_template")
		nowStr := db.FormatUTCTime(db.NowUTC())
		res, err := h.Store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?)
		`, sku, pname, price, mode, tmpl, nowStr, nowStr)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		return map[string]any{"ok": true, "id": id, "sku_code": sku}, nil

	case "manage_supplier":
		act := argStr(args, "action")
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
			if baseURL != "" {
				if _, err := security.AssertURLAllowed(ctx, baseURL, false); err != nil {
					return nil, err
				}
			}
			sealedKey, err := h.Store.SealSecret(strings.TrimSpace(argStr(args, "api_key")))
			if err != nil {
				return nil, err
			}
			nowStr := db.FormatUTCTime(db.NowUTC())
			res, err := h.Store.DB.ExecContext(ctx, `
				INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
				VALUES (?, ?, ?, ?, '{}', 1, ?, ?)
			`, name, adapter, baseURL, sealedKey, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id}, nil
		case "delete":
			id := argInt64(args, "supplier_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM suppliers WHERE id = ?`, id)
			return map[string]any{"ok": err == nil}, err
		default:
			rows, err := rdb.QueryContext(ctx, `SELECT id, name, adapter, base_url, enabled, last_status FROM suppliers ORDER BY id ASC`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []map[string]any{}
			for rows.Next() {
				var id int64
				var sname, adp, burl, st string
				var en bool
				if rows.Scan(&id, &sname, &adp, &burl, &en, &st) == nil {
					out = append(out, map[string]any{"id": id, "name": sname, "adapter": adp, "base_url": burl, "enabled": en, "last_status": st})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"suppliers": out}, nil
		}

	case "list_orders":
		limit := int(argInt64(args, "limit", 50))
		if limit < 1 || limit > 200 {
			limit = 50
		}
		rows, err := rdb.QueryContext(ctx, `SELECT id, order_no, COALESCE(NULLIF(channel,''),'xianyu'), item_title, amount, status FROM orders ORDER BY id DESC LIMIT ?`, limit)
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
		act := argStr(args, "action")
		switch act {
		case "approve":
			id := argInt64(args, "listing_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'approved', updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), id)
			return map[string]any{"ok": err == nil, "id": id, "status": "approved"}, err
		case "delete":
			id := argInt64(args, "listing_id", 0)
			_, err := h.Store.DB.ExecContext(ctx, `DELETE FROM listings WHERE id = ?`, id)
			return map[string]any{"ok": err == nil, "id": id}, err
		default:
			nowStr := db.FormatUTCTime(db.NowUTC())
			res, err := h.Store.DB.ExecContext(ctx, `
				INSERT INTO listings (account_id, title, description, price, quantity, status, created_at, updated_at)
				VALUES (?, ?, ?, ?, 1, 'draft', ?, ?)
			`, argInt64(args, "account_id", 0), argStr(args, "title"), argStr(args, "description"), argFloat(args, "price_cny", 0), nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			return map[string]any{"ok": true, "id": id, "status": "draft"}, nil
		}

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

	// v2 Tools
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
			res, err := h.Store.DB.ExecContext(ctx, `
				INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
				VALUES (?, ?, ?, 1, ?, '{}', ?, ?)
			`, argStr(args, "code"), argStr(args, "name"), argStr(args, "kind"), argStr(args, "secret"), nowStr, nowStr)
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

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}
