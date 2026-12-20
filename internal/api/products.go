package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

type productDTO struct {
	ID                   int64             `json:"id"`
	SKUCode              string            `json:"sku_code"`
	Name                 string            `json:"name"`
	DefaultPriceCNY      float64           `json:"default_price_cny"`
	MinPriceCNY          float64           `json:"min_price_cny"`
	DeliveryMode         string            `json:"delivery_mode"`
	DeliveryTemplate     string            `json:"delivery_template"`
	TitleKeywords        []string          `json:"title_keywords"`
	WebhookURL           string            `json:"webhook_url"`
	WebhookMethod        string            `json:"webhook_method"`
	WebhookHeaders       map[string]string `json:"webhook_headers"`
	WebhookBodyTemplate  string            `json:"webhook_body_template"`
	WebhookResponseField string            `json:"webhook_response_field"`
	WebhookTimeoutSec    int               `json:"webhook_timeout_sec"`
	LowStockAlert        int               `json:"low_stock_alert"`
	LowStockThreshold    int               `json:"low_stock_threshold"`
	AutoRelist           bool              `json:"auto_relist"`
	Active               bool              `json:"active"`
	StockAvailable       int               `json:"stock_available"`
	StockLocked          int               `json:"stock_locked"`
	StockUsed            int               `json:"stock_used"`
	StockExpired         int               `json:"stock_expired"`
	SupplierID           *int64            `json:"supplier_id"`
	UpstreamSKU          string            `json:"upstream_sku"`
	SupplierParams       map[string]any    `json:"supplier_params"`
	MarginGuard          bool              `json:"margin_guard"`
	MinProfitCNY         float64           `json:"min_profit_cny"`
	MaxCostCNY           *float64          `json:"max_cost_cny"`
	SupplierName         *string           `json:"supplier_name"`
	SupplierAdapter      *string           `json:"supplier_adapter"`
	WarrantyType         string            `json:"warranty_type"`
	AutoDownshelfOnOOS   bool              `json:"auto_downshelf_on_oos"`
	OOSStrategy          string            `json:"oos_strategy"`
	OOSHikePriceCNY      float64           `json:"oos_hike_price_cny"`
	UpstreamStock        *int              `json:"upstream_stock"`
	UpstreamCostCNY      *float64          `json:"upstream_cost_cny"`
	PriceRefCostCNY      *float64          `json:"price_ref_cost_cny,omitempty"`
	UpstreamCheckedAt    *string           `json:"upstream_checked_at"`
	UpstreamGoneStreak   int               `json:"upstream_gone_streak,omitempty"`
	UpstreamGoneSince    *string           `json:"upstream_gone_since,omitempty"`
	ArchivedAt           *string           `json:"archived_at,omitempty"`
	FAQGuide             string            `json:"faq_guide"`
	ListingOnlineCount   int               `json:"listing_online_count"`
	ListingTotalCount    int               `json:"listing_total_count"`
	ListingMinPriceCNY   *float64          `json:"listing_min_price_cny"`
	ListingMaxPriceCNY   *float64          `json:"listing_max_price_cny"`
}

func (s *Server) queryProducts(ctx context.Context, singleID *int64) ([]productDTO, error) {
	return s.queryProductsFiltered(ctx, singleID, false)
}

func (s *Server) queryProductsFiltered(ctx context.Context, singleID *int64, includeArchived bool) ([]productDTO, error) {
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsurePhase2Migrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureAutopilotMigrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	where := ""
	args := []any{nowStr, nowStr}
	if singleID != nil {
		where = "WHERE p.id = ?"
		args = append(args, *singleID)
	} else if !includeArchived {
		where = "WHERE p.archived_at IS NULL"
	}
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT p.id, p.sku_code, p.name, p.default_price_cny, COALESCE(p.min_price_cny, 0),
		       p.delivery_mode, p.delivery_template,
		       p.title_keywords_json, p.webhook_url, p.webhook_method, p.webhook_headers_json,
		       p.webhook_body_template, p.webhook_response_field, p.webhook_timeout_sec,
		       p.low_stock_alert, COALESCE(p.low_stock_threshold, p.low_stock_alert, 5),
		       p.auto_relist, p.active,
		       p.supplier_id, p.upstream_sku, p.supplier_params_json,
		       p.margin_guard, p.min_profit_cny, p.max_cost_cny,
		       s.name, s.adapter, p.warranty_type, p.auto_downshelf_on_oos,
		       COALESCE(p.oos_strategy, ''), COALESCE(p.oos_hike_price_cny, 0),
		       p.upstream_stock, p.upstream_cost_cny, p.price_ref_cost_cny, p.upstream_checked_at,
		       COALESCE(p.upstream_gone_streak, 0), p.upstream_gone_since, p.archived_at,
		       COALESCE(p.faq_guide, ''),
		       COALESCE(SUM(CASE WHEN i.id IS NOT NULL AND COALESCE(NULLIF(TRIM(i.status), ''), 'available') = 'available' AND i.consumed_at IS NULL AND (i.expires_at IS NULL OR TRIM(i.expires_at) = '' OR julianday(i.expires_at) > julianday(?)) THEN 1 ELSE 0 END), 0) AS stock_avail,
		       COALESCE(SUM(CASE WHEN i.id IS NOT NULL AND i.status = 'locked' AND i.consumed_at IS NULL THEN 1 ELSE 0 END), 0) AS stock_locked,
		       COALESCE(SUM(CASE WHEN i.id IS NOT NULL AND (i.consumed_at IS NOT NULL OR i.status = 'consumed') THEN 1 ELSE 0 END), 0) AS stock_used,
		       COALESCE(SUM(CASE WHEN i.id IS NOT NULL AND i.consumed_at IS NULL AND COALESCE(i.status, 'available') NOT IN ('locked', 'consumed') AND (i.status = 'expired' OR (i.expires_at IS NOT NULL AND TRIM(i.expires_at) != '' AND julianday(i.expires_at) <= julianday(?))) THEN 1 ELSE 0 END), 0) AS stock_expired,
		       (SELECT COUNT(*) FROM platform_items pi WHERE pi.product_id = p.id AND LOWER(pi.status) = 'online') AS listing_online,
		       (SELECT COUNT(*) FROM platform_items pi WHERE pi.product_id = p.id AND LOWER(COALESCE(pi.status, '')) != 'deleted') AS listing_total,
		       (SELECT MIN(CASE WHEN COALESCE(pi.oos_protected, 0) = 1 AND COALESCE(pi.pre_oos_price_cny, 0) > 0 THEN pi.pre_oos_price_cny ELSE pi.price_cny END) FROM platform_items pi WHERE pi.product_id = p.id AND LOWER(pi.status) = 'online' AND pi.price_cny > 0) AS listing_min,
		       (SELECT MAX(CASE WHEN COALESCE(pi.oos_protected, 0) = 1 AND COALESCE(pi.pre_oos_price_cny, 0) > 0 THEN pi.pre_oos_price_cny ELSE pi.price_cny END) FROM platform_items pi WHERE pi.product_id = p.id AND LOWER(pi.status) = 'online' AND pi.price_cny > 0) AS listing_max
		FROM products p
		LEFT JOIN suppliers s ON s.id = p.supplier_id
		LEFT JOIN inventory_items i ON i.product_id = p.id
		`+where+`
		GROUP BY p.id
		ORDER BY p.id DESC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []productDTO{}
	for rows.Next() {
		var (
			d             productDTO
			kwJSON        string
			whHeadersJSON string
			supID         sql.NullInt64
			supParamsJSON string
			maxCost       sql.NullFloat64
			supName       sql.NullString
			supAdapter    sql.NullString
			upStock       sql.NullInt64
			upCost        sql.NullFloat64
			priceRefCost  sql.NullFloat64
			upChecked     sql.NullString
			goneSince     sql.NullString
			archivedAt    sql.NullString
			listingMin    sql.NullFloat64
			listingMax    sql.NullFloat64
		)
		if err := rows.Scan(
			&d.ID, &d.SKUCode, &d.Name, &d.DefaultPriceCNY, &d.MinPriceCNY,
			&d.DeliveryMode, &d.DeliveryTemplate,
			&kwJSON, &d.WebhookURL, &d.WebhookMethod, &whHeadersJSON,
			&d.WebhookBodyTemplate, &d.WebhookResponseField, &d.WebhookTimeoutSec,
			&d.LowStockAlert, &d.LowStockThreshold,
			&d.AutoRelist, &d.Active,
			&supID, &d.UpstreamSKU, &supParamsJSON,
			&d.MarginGuard, &d.MinProfitCNY, &maxCost,
			&supName, &supAdapter, &d.WarrantyType, &d.AutoDownshelfOnOOS,
			&d.OOSStrategy, &d.OOSHikePriceCNY,
			&upStock, &upCost, &priceRefCost, &upChecked,
			&d.UpstreamGoneStreak, &goneSince, &archivedAt, &d.FAQGuide,
			&d.StockAvailable, &d.StockLocked, &d.StockUsed, &d.StockExpired,
			&d.ListingOnlineCount, &d.ListingTotalCount, &listingMin, &listingMax,
		); err != nil {
			continue
		}
		if d.LowStockThreshold <= 0 && d.LowStockAlert > 0 {
			d.LowStockThreshold = d.LowStockAlert
		}
		if d.LowStockAlert <= 0 && d.LowStockThreshold > 0 {
			d.LowStockAlert = d.LowStockThreshold
		}
		d.TitleKeywords = []string{}
		_ = json.Unmarshal([]byte(kwJSON), &d.TitleKeywords)
		d.WebhookHeaders = map[string]string{}
		_ = json.Unmarshal([]byte(whHeadersJSON), &d.WebhookHeaders)
		d.SupplierParams = map[string]any{}
		_ = json.Unmarshal([]byte(supParamsJSON), &d.SupplierParams)
		if supID.Valid {
			v := supID.Int64
			d.SupplierID = &v
		}
		if maxCost.Valid {
			v := maxCost.Float64
			d.MaxCostCNY = &v
		}
		if supName.Valid && supName.String != "" {
			v := supName.String
			d.SupplierName = &v
		}
		if supAdapter.Valid && supAdapter.String != "" {
			v := supAdapter.String
			d.SupplierAdapter = &v
		}
		if upStock.Valid {
			v := int(upStock.Int64)
			d.UpstreamStock = &v
		}
		if upCost.Valid {
			v := upCost.Float64
			d.UpstreamCostCNY = &v
		}
		if priceRefCost.Valid {
			v := priceRefCost.Float64
			d.PriceRefCostCNY = &v
		}
		if listingMin.Valid && listingMin.Float64 > 0 {
			v := listingMin.Float64
			d.ListingMinPriceCNY = &v
		}
		if listingMax.Valid && listingMax.Float64 > 0 {
			v := listingMax.Float64
			d.ListingMaxPriceCNY = &v
		}
		d.UpstreamCheckedAt = nullStrPtr(upChecked.String)
		d.UpstreamGoneSince = nullStrPtr(goneSince.String)
		d.ArchivedAt = nullStrPtr(archivedAt.String)
		out = append(out, d)
	}
	return out, nil
}

func (s *Server) handleListProducts(w http.ResponseWriter, r *http.Request) {
	includeArchived := false
	if v := parseQueryBoolPtr(r, "include_archived"); v != nil {
		includeArchived = *v
	}
	list, err := s.queryProductsFiltered(r.Context(), nil, includeArchived)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateProduct(w http.ResponseWriter, r *http.Request) {
	if err := db.EnsureStockOpsMigrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	var body struct {
		SKUCode              string            `json:"sku_code"`
		Name                 string            `json:"name"`
		Description          string            `json:"description"`
		DefaultPriceCNY      float64           `json:"default_price_cny"`
		MinPriceCNY          float64           `json:"min_price_cny"`
		DeliveryMode         string            `json:"delivery_mode"`
		DeliveryTemplate     string            `json:"delivery_template"`
		TitleKeywords        []string          `json:"title_keywords"`
		WebhookURL           string            `json:"webhook_url"`
		WebhookMethod        string            `json:"webhook_method"`
		WebhookHeaders       map[string]string `json:"webhook_headers"`
		WebhookBodyTemplate  string            `json:"webhook_body_template"`
		WebhookResponseField string            `json:"webhook_response_field"`
		WebhookTimeoutSec    int               `json:"webhook_timeout_sec"`
		LowStockAlert        *int              `json:"low_stock_alert"`
		LowStockThreshold    *int              `json:"low_stock_threshold"`
		AutoRelist           bool              `json:"auto_relist"`
		Active               *bool             `json:"active"`
		SupplierID           *int64            `json:"supplier_id"`
		UpstreamSKU          string            `json:"upstream_sku"`
		SupplierParams       map[string]any    `json:"supplier_params"`
		MarginGuard          *bool             `json:"margin_guard"`
		MinProfitCNY         float64           `json:"min_profit_cny"`
		MaxCostCNY           *float64          `json:"max_cost_cny"`
		WarrantyType         string            `json:"warranty_type"`
		AutoDownshelfOnOOS   *bool             `json:"auto_downshelf_on_oos"`
		OOSStrategy          string            `json:"oos_strategy"`
		OOSHikePriceCNY      float64           `json:"oos_hike_price_cny"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if strings.TrimSpace(body.SKUCode) == "" || strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "sku_code 和 name 不能为空")
		return
	}
	if body.DeliveryMode == "" {
		body.DeliveryMode = "stock"
	}
	if body.WebhookMethod == "" {
		body.WebhookMethod = "POST"
	}
	if body.WebhookResponseField == "" {
		body.WebhookResponseField = "content"
	}
	if body.WebhookTimeoutSec <= 0 {
		body.WebhookTimeoutSec = 15
	}
	if body.WarrantyType == "" {
		body.WarrantyType = "first_login"
	}
	threshold := fulfillment.DefaultLowStockThreshold
	if body.LowStockThreshold != nil {
		threshold = *body.LowStockThreshold
	} else if body.LowStockAlert != nil {
		threshold = *body.LowStockAlert
	}
	if threshold < 0 {
		threshold = 0
	}
	minPrice := body.MinPriceCNY
	if minPrice < 0 {
		minPrice = 0
	}

	active := true
	if body.Active != nil {
		active = *body.Active
	}
	marginGuard := true
	if body.MarginGuard != nil {
		marginGuard = *body.MarginGuard
	}
	autoDownshelf := true
	if body.AutoDownshelfOnOOS != nil {
		autoDownshelf = *body.AutoDownshelfOnOOS
	}
	oosStrategy := strings.TrimSpace(body.OOSStrategy)
	switch oosStrategy {
	case "", "price_hike", "downshelf", "alert_only":
	default:
		writeError(w, http.StatusBadRequest, "oos_strategy 必须为 price_hike / downshelf / alert_only 或空")
		return
	}
	oosHikePrice := body.OOSHikePriceCNY
	if oosHikePrice < 0 {
		oosHikePrice = 0
	}
	kwJSON, _ := json.Marshal(body.TitleKeywords)
	if body.TitleKeywords == nil {
		kwJSON = []byte("[]")
	}
	whHeadersJSON, _ := json.Marshal(body.WebhookHeaders)
	if body.WebhookHeaders == nil {
		whHeadersJSON = []byte("{}")
	}
	supParamsJSON, _ := json.Marshal(body.SupplierParams)
	if body.SupplierParams == nil {
		supParamsJSON = []byte("{}")
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO products (
			sku_code, name, description, default_price_cny, min_price_cny, delivery_mode, delivery_template,
			title_keywords_json, image_paths, webhook_url, webhook_method, webhook_headers_json,
			webhook_body_template, webhook_response_field, webhook_timeout_sec,
			supplier_id, upstream_sku, supplier_params_json, margin_guard, min_profit_cny, max_cost_cny,
			low_stock_alert, low_stock_threshold, auto_relist, active, warranty_type, auto_downshelf_on_oos,
			oos_strategy, oos_hike_price_cny, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '[]', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, strings.TrimSpace(body.SKUCode), strings.TrimSpace(body.Name), body.Description, body.DefaultPriceCNY, minPrice,
		body.DeliveryMode, body.DeliveryTemplate, string(kwJSON), body.WebhookURL, body.WebhookMethod, string(whHeadersJSON),
		body.WebhookBodyTemplate, body.WebhookResponseField, body.WebhookTimeoutSec,
		body.SupplierID, body.UpstreamSKU, string(supParamsJSON), boolToInt(marginGuard), body.MinProfitCNY, body.MaxCostCNY,
		threshold, threshold, boolToInt(body.AutoRelist), boolToInt(active), body.WarrantyType, boolToInt(autoDownshelf),
		oosStrategy, oosHikePrice, nowStr, nowStr,
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("创建商品失败: %v", err))
		return
	}
	id, _ := res.LastInsertId()
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "product.create", fmt.Sprintf("创建商品 %s", body.SKUCode))
	list, _ := s.queryProducts(r.Context(), &id)
	if len(list) == 0 {
		writeError(w, http.StatusInternalServerError, "查询商品失败")
		return
	}
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handlePatchProduct(w http.ResponseWriter, r *http.Request) {
	if err := db.EnsureStockOpsMigrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if err := db.EnsurePhase2Migrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if err := db.EnsureAutopilotMigrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	strFields := map[string]string{
		"sku_code":               "sku_code",
		"name":                   "name",
		"description":            "description",
		"delivery_mode":          "delivery_mode",
		"delivery_template":      "delivery_template",
		"webhook_url":            "webhook_url",
		"webhook_method":         "webhook_method",
		"webhook_body_template":  "webhook_body_template",
		"webhook_response_field": "webhook_response_field",
		"upstream_sku":           "upstream_sku",
		"warranty_type":          "warranty_type",
		"faq_guide":              "faq_guide",
	}
	for k, col := range strFields {
		if v, ok := raw[k]; ok && v != nil {
			sets = append(sets, col+" = ?")
			args = append(args, fmt.Sprint(v))
		}
	}
	for _, k := range []string{"default_price_cny", "min_profit_cny", "min_price_cny", "oos_hike_price_cny"} {
		if v, ok := raw[k]; ok && v != nil {
			if f, ok := suppliers.ToFloat(v); ok {
				if (k == "min_price_cny" || k == "oos_hike_price_cny") && f < 0 {
					f = 0
				}
				sets = append(sets, k+" = ?")
				args = append(args, f)
			}
		}
	}
	if v, ok := raw["oos_strategy"]; ok && v != nil {
		st := strings.TrimSpace(fmt.Sprint(v))
		switch st {
		case "", "price_hike", "downshelf", "alert_only":
			sets = append(sets, "oos_strategy = ?")
			args = append(args, st)
		default:
			writeError(w, http.StatusBadRequest, "oos_strategy 必须为 price_hike / downshelf / alert_only 或空")
			return
		}
	}
	if v, ok := raw["max_cost_cny"]; ok {
		if v == nil {
			sets = append(sets, "max_cost_cny = NULL")
		} else if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "max_cost_cny = ?")
			args = append(args, f)
		}
	}
	if _, hasPrice := raw["default_price_cny"]; hasPrice {
		sets = append(sets, "price_ref_cost_cny = upstream_cost_cny")
	} else if _, hasMaxCost := raw["max_cost_cny"]; hasMaxCost {
		sets = append(sets, "price_ref_cost_cny = upstream_cost_cny")
	}
	if v, ok := raw["supplier_id"]; ok {
		if v == nil {
			sets = append(sets, "supplier_id = NULL")
		} else if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "supplier_id = ?")
			args = append(args, int64(f))
		}
	}
	if v, ok := raw["webhook_timeout_sec"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "webhook_timeout_sec = ?")
			args = append(args, int(f))
		}
	}

	thresholdChanged := false
	if v, ok := raw["low_stock_threshold"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			th := int(f)
			if th < 0 {
				th = 0
			}
			sets = append(sets, "low_stock_threshold = ?", "low_stock_alert = ?")
			args = append(args, th, th)
			thresholdChanged = true
		}
	} else if v, ok := raw["low_stock_alert"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			th := int(f)
			if th < 0 {
				th = 0
			}
			sets = append(sets, "low_stock_alert = ?", "low_stock_threshold = ?")
			args = append(args, th, th)
			thresholdChanged = true
		}
	}

	for _, k := range []string{"auto_relist", "active", "margin_guard", "auto_downshelf_on_oos"} {
		if v, ok := raw[k]; ok {
			if b, ok := v.(bool); ok {
				sets = append(sets, k+" = ?")
				args = append(args, boolToInt(b))
			}
		}
	}
	jsonFields := map[string]string{
		"title_keywords":  "title_keywords_json",
		"webhook_headers": "webhook_headers_json",
		"supplier_params": "supplier_params_json",
	}
	for k, col := range jsonFields {
		if v, ok := raw[k]; ok && v != nil {
			b, _ := json.Marshal(v)
			sets = append(sets, col+" = ?")
			args = append(args, string(b))
		}
	}

	args = append(args, id)
	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE products SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}
	if thresholdChanged {
		fulfillment.NotifyStockChange(r.Context(), s.Store, s.NotifySvc, id)
	}
	list, _ := s.queryProducts(r.Context(), &id)
	if len(list) == 0 {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleDeleteProduct(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `DELETE FROM products WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) loadProductRow(ctx context.Context, id int64) (*db.Product, error) {
	var (
		p          db.Product
		supplierID sql.NullInt64
		maxCost    sql.NullFloat64
	)
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, sku_code, name, description, default_price_cny, delivery_mode, delivery_template,
		       webhook_url, webhook_method, webhook_headers_json, webhook_body_template,
		       webhook_response_field, webhook_timeout_sec, supplier_id, upstream_sku,
		       supplier_params_json, margin_guard, min_profit_cny, max_cost_cny, active, warranty_type
		FROM products WHERE id = ?
	`, id).Scan(
		&p.ID, &p.SKUCode, &p.Name, &p.Description, &p.DefaultPriceCNY, &p.DeliveryMode, &p.DeliveryTemplate,
		&p.WebhookURL, &p.WebhookMethod, &p.WebhookHeadersJSON, &p.WebhookBodyTemplate,
		&p.WebhookResponseField, &p.WebhookTimeoutSec, &supplierID, &p.UpstreamSKU,
		&p.SupplierParamsJSON, &p.MarginGuard, &p.MinProfitCNY, &maxCost, &p.Active, &p.WarrantyType,
	)
	if err != nil {
		return nil, err
	}
	if supplierID.Valid {
		v := supplierID.Int64
		p.SupplierID = &v
	}
	if maxCost.Valid {
		v := maxCost.Float64
		p.MaxCostCNY = &v
	}
	return &p, nil
}

func renderProductDryRunPreview(prod *db.Product, sampleVal string, amountCNY float64) string {
	if prod == nil {
		return sampleVal
	}
	if amountCNY <= 0 {
		amountCNY = prod.DefaultPriceCNY
	}
	previewOrder := &db.Order{
		OrderNo:   "DRYRUN-ORDER-001",
		BuyerID:   "dryrun-buyer",
		ItemID:    prod.SKUCode,
		ItemTitle: prod.Name,
		Amount:    amountCNY,
		Quantity:  1,
	}
	var items []string
	if strings.TrimSpace(sampleVal) != "" {
		items = []string{sampleVal}
	}
	return fulfillment.RenderMultiDeliveryTemplate(prod.DeliveryTemplate, items, previewOrder, prod, "")
}

func (s *Server) runTestProductWebhook(w http.ResponseWriter, r *http.Request, prod *db.Product, amountCNY float64) {
	if amountCNY <= 0 {
		amountCNY = prod.DefaultPriceCNY
	}
	res, err := suppliers.CallWebhookSupplier(r.Context(), prod, suppliers.WebhookRequest{
		OrderNo:   "dryrun-test-order",
		AccountID: "dryrun",
		BuyerID:   "dryrun-buyer",
		ItemID:    prod.SKUCode,
		Quantity:  1,
		AmountCNY: amountCNY,
		DryRun:    true,
	}, s.SupplierOpts...)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"mode":    "webhook",
			"dry_run": true,
			"spent":   false,
			"error":   err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"mode":           "webhook",
		"dry_run":        true,
		"spent":          false,
		"status_code":    res.StatusCode,
		"cost_cny":       res.CostCNY,
		"sample_content": renderProductDryRunPreview(prod, res.Content, amountCNY),
		"message":        "Webhook 试运行通过（未扣款）",
	})
}

func (s *Server) handleTestProductWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	prod, err := s.loadProductRow(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}
	s.runTestProductWebhook(w, r, prod, prod.DefaultPriceCNY)
}

func (s *Server) handleTestProductDelivery(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureStockOpsMigrations(r.Context(), s.Store.DB)
	_ = db.EnsurePhase2Migrations(r.Context(), s.Store.DB)
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	var body struct {
		AmountCNY *float64 `json:"amount_cny"`
	}
	_ = decodeJSON(r, &body)
	prod, err := s.loadProductRow(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}
	var amount float64
	if body.AmountCNY != nil && *body.AmountCNY > 0 {
		amount = *body.AmountCNY
	} else {
		var listingMin sql.NullFloat64
		if qErr := s.Store.Reader().QueryRowContext(r.Context(), `
			SELECT MIN(CASE WHEN COALESCE(oos_protected, 0) = 1 AND COALESCE(pre_oos_price_cny, 0) > 0 THEN pre_oos_price_cny ELSE price_cny END)
			FROM platform_items
			WHERE product_id = ? AND LOWER(status) = 'online' AND price_cny > 0
		`, prod.ID).Scan(&listingMin); qErr == nil && listingMin.Valid && listingMin.Float64 > 0 {
			amount = listingMin.Float64
		} else if prod.DefaultPriceCNY > 0 {
			amount = prod.DefaultPriceCNY
		} else {
			var upCost sql.NullFloat64
			if qErr := s.Store.Reader().QueryRowContext(r.Context(), `
				SELECT upstream_cost_cny FROM products WHERE id = ?
			`, prod.ID).Scan(&upCost); qErr == nil && upCost.Valid && upCost.Float64 > 0 {
				amount = upCost.Float64 + math.Max(0, prod.MinProfitCNY) + 2.0
			}
		}
	}

	switch strings.ToLower(prod.DeliveryMode) {
	case "supplier":
		if avail := s.countAvailableLocalCards(r.Context(), prod.ID); avail > 0 {
			s.writeStockDryRun(w, r, prod, amount, true)
			return
		}
		var sup *db.Supplier
		if prod.SupplierID != nil {
			sup, _ = s.loadSupplierRow(r.Context(), *prod.SupplierID)
		}
		res := suppliers.DryRunDelivery(r.Context(), sup, prod, amount, s.SupplierOpts...)
		if res != nil && res.OK {
			res.SampleContent = renderProductDryRunPreview(prod, "[模拟上游返回的卡密/账号凭证]", amount)
		}
		writeJSON(w, http.StatusOK, res)
	case "webhook":
		s.runTestProductWebhook(w, r, prod, amount)
	case "stock":
		s.writeStockDryRun(w, r, prod, amount, false)
	default:
		preview := renderProductDryRunPreview(prod, "", amount)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             strings.TrimSpace(prod.DeliveryTemplate) != "",
			"mode":           "text",
			"dry_run":        true,
			"spent":          false,
			"preview":        preview,
			"sample_content": preview,
			"message":        "固定话术模式预览成功",
		})
	}
}

func (s *Server) countAvailableLocalCards(ctx context.Context, productID int64) int {
	nowStr := db.FormatUTCTime(db.NowUTC())
	var avail int
	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(COUNT(*), 0)
		FROM inventory_items
		WHERE product_id = ?
		  AND COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available'
		  AND consumed_at IS NULL
		  AND `+db.StockUnexpiredCond+`
	`, productID, nowStr).Scan(&avail); err != nil {
		slog.Warn("count available local cards for dry-run failed", "product_id", productID, "err", err)
		return 0
	}
	return avail
}

func (s *Server) writeStockDryRun(w http.ResponseWriter, r *http.Request, prod *db.Product, amount float64, hybrid bool) {
	nowStr := db.FormatUTCTime(db.NowUTC())
	var avail, locked, expired int
	if qErr := s.Store.Reader().QueryRowContext(r.Context(), `
		SELECT
			COALESCE(SUM(CASE WHEN COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'locked' AND consumed_at IS NULL THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN consumed_at IS NULL AND COALESCE(status, 'available') NOT IN ('locked', 'consumed') AND (status = 'expired' OR (`+db.StockExpiredCond+`)) THEN 1 ELSE 0 END), 0)
		FROM inventory_items
		WHERE product_id = ?
	`, nowStr, nowStr, prod.ID).Scan(&avail, &locked, &expired); qErr != nil {
		slog.Warn("query dry-run stock counts failed", "product_id", prod.ID, "err", qErr)
	}
	var nextMasked string
	var rawNext string
	if avail > 0 {
		if err := s.Store.Reader().QueryRowContext(r.Context(), `
			SELECT content FROM inventory_items
			WHERE product_id = ?
			  AND COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available'
			  AND consumed_at IS NULL
			  AND `+db.StockUnexpiredCond+`
			ORDER BY id ASC LIMIT 1
		`, prod.ID, nowStr).Scan(&rawNext); err == nil && strings.TrimSpace(rawNext) != "" {
			nextMasked = maskCardContent(rawNext)
		}
	}
	sampleMsg := ""
	if nextMasked != "" {
		sampleMsg = renderProductDryRunPreview(prod, nextMasked, amount)
	}
	msg := fmt.Sprintf("本地库存试运行：当前可用卡密 %d 条（锁定 %d 条，已过期 %d 条，未消耗）", avail, locked, expired)
	if hybrid {
		msg = fmt.Sprintf("货源代发规则·卡密优先：当前可用卡密 %d 条，实际发货将优先使用本地卡密（不调用上游、不扣费）", avail)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             avail > 0,
		"mode":           "stock",
		"dry_run":        true,
		"spent":          false,
		"available":      avail,
		"locked":         locked,
		"expired":        expired,
		"sample_content": sampleMsg,
		"message":        msg,
	})
}
