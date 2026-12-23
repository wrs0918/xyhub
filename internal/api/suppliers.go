package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

type supplierDTO struct {
	ID           int64          `json:"id"`
	Name         string         `json:"name"`
	Adapter      string         `json:"adapter"`
	AdapterLabel string         `json:"adapter_label,omitempty"`
	BaseURL      string         `json:"base_url"`
	Enabled      bool           `json:"enabled"`
	HasKey       bool           `json:"has_key"`
	Config          map[string]any `json:"config"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
	DeliveryProfile map[string]any `json:"delivery_profile,omitempty"`
	LastStatus      string         `json:"last_status"`
	LastError    *string        `json:"last_error"`
	Balance      map[string]any `json:"balance"`
	ProductCount int            `json:"product_count"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
}

func (s *Server) loadSupplierRow(ctx context.Context, id int64) (*db.Supplier, error) {
	var (
		sup     db.Supplier
		lastBal sql.NullFloat64
		lastChk sql.NullString
	)
	err := s.Store.DB.QueryRowContext(ctx, `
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
	if sup.APIKey, err = s.Store.OpenSecret(sup.APIKey); err != nil {
		return nil, fmt.Errorf("decrypt supplier #%d api_key: %w", id, err)
	}
	if sup.ConfigJSON, err = s.Store.OpenSupplierConfig(sup.ConfigJSON); err != nil {
		return nil, fmt.Errorf("decrypt supplier #%d config_json: %w", id, err)
	}
	if lastBal.Valid {
		v := lastBal.Float64
		sup.LastBalance = &v
	}
	sup.LastCheckedAt, _ = db.ParseNullUTCTime(lastChk)
	return &sup, nil
}

func (s *Server) querySuppliers(ctx context.Context, singleID *int64) ([]supplierDTO, error) {
	if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}
	where := ""
	args := []any{}
	if singleID != nil {
		where = "WHERE s.id = ?"
		args = append(args, *singleID)
	}
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT s.id, s.name, s.adapter, s.base_url, s.api_key, s.config_json, s.enabled,
		       s.last_status, s.last_error, s.last_balance, s.balance_currency, s.last_checked_at,
		       s.created_at, s.updated_at,
		       (
		           SELECT COUNT(DISTINCT pid) FROM (
		               SELECT p.id AS pid FROM products p WHERE p.supplier_id = s.id
		               UNION
		               SELECT psb.product_id AS pid FROM product_supplier_bindings psb WHERE psb.supplier_id = s.id
		           )
		       ) AS prod_cnt
		FROM suppliers s
		`+where+`
		ORDER BY s.id ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []supplierDTO{}
	for rows.Next() {
		var (
			d         supplierDTO
			apiKey    string
			cfgJSON   string
			lastErr   string
			lastBal   sql.NullFloat64
			balCurr   string
			lastChk   sql.NullString
		)
		if err := rows.Scan(
			&d.ID, &d.Name, &d.Adapter, &d.BaseURL, &apiKey, &cfgJSON, &d.Enabled,
			&d.LastStatus, &lastErr, &lastBal, &balCurr, &lastChk,
			&d.CreatedAt, &d.UpdatedAt, &d.ProductCount,
		); err != nil {
			continue
		}
		if openedKey, decErr := s.Store.OpenSecret(apiKey); decErr == nil {
			apiKey = openedKey
		} else {
			slog.Warn("decrypt supplier api_key failed", "supplier_id", d.ID, "error", decErr)
		}
		if openedCfg, decErr := s.Store.OpenSupplierConfig(cfgJSON); decErr == nil {
			cfgJSON = openedCfg
		} else {
			slog.Warn("decrypt supplier config_json failed", "supplier_id", d.ID, "error", decErr)
			cfgJSON = "{}"
		}
		d.HasKey = strings.TrimSpace(apiKey) != ""
		d.Config = security.RedactConfig(suppliers.ParseJSONMap(cfgJSON))
		d.LastError = nullStrPtr(lastErr)
		if lastBal.Valid {
			curr := balCurr
			if curr == "" {
				curr = "USD"
			}
			d.Balance = map[string]any{
				"amount":     lastBal.Float64,
				"currency":   curr,
				"checked_at": nullStrPtr(lastChk.String),
			}
		}
		if adp, err := suppliers.BuildAdapter(&db.Supplier{
			ID: d.ID, Name: d.Name, Adapter: d.Adapter, BaseURL: d.BaseURL, APIKey: apiKey, ConfigJSON: cfgJSON,
		}, s.SupplierOpts...); err == nil {
			d.AdapterLabel = adp.Label()
			caps := adp.Capabilities()
			d.Capabilities = map[string]any{
				"balance":      caps.Balance,
				"catalog":      caps.Catalog,
				"price_lookup": caps.PriceLookup,
				"order_lookup": caps.OrderLookup,
			}
			if gh, ok := adp.(*suppliers.GenericHTTPAdapter); ok {
				d.DeliveryProfile = gh.DeliveryProfile()
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Server) handleListSupplierAdapters(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, suppliers.AdapterPresets())
}

func (s *Server) handleListSuppliers(w http.ResponseWriter, r *http.Request) {
	list, err := s.querySuppliers(r.Context(), nil)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetSupplier(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	list, err := s.querySuppliers(r.Context(), &id)
	if err != nil || len(list) == 0 {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleCreateSupplier(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string         `json:"name"`
		Adapter string         `json:"adapter"`
		BaseURL string         `json:"base_url"`
		APIKey  string         `json:"api_key"`
		Config  map[string]any `json:"config"`
		Enabled *bool          `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "供货商名称不能为空")
		return
	}
	adapter := strings.TrimSpace(body.Adapter)
	if adapter == "" {
		adapter = "generic_http"
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	cfgJSON, _ := json.Marshal(body.Config)
	if body.Config == nil {
		cfgJSON = []byte("{}")
	}

	sealedKey, err := s.Store.SealSecret(strings.TrimSpace(body.APIKey))
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	sealedCfg, err := s.Store.SealSupplierConfig(string(cfgJSON))
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO suppliers (
			name, adapter, base_url, api_key, config_json, enabled, last_status, last_error, balance_currency, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, 'unknown', '', 'USD', ?, ?)
	`, strings.TrimSpace(body.Name), adapter, strings.TrimSpace(body.BaseURL), sealedKey, sealedCfg, boolToInt(enabled), nowStr, nowStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("创建供货商失败: %v", err))
		return
	}
	id, _ := res.LastInsertId()
	list, _ := s.querySuppliers(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handlePatchSupplier(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	var body struct {
		Name        *string        `json:"name"`
		Adapter     *string        `json:"adapter"`
		BaseURL     *string        `json:"base_url"`
		APIKey      *string        `json:"api_key"`
		ClearAPIKey bool           `json:"clear_api_key"`
		Config      map[string]any `json:"config"`
		Enabled     *bool          `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	if body.Name != nil {
		sets = append(sets, "name = ?")
		args = append(args, strings.TrimSpace(*body.Name))
	}
	if body.Adapter != nil {
		sets = append(sets, "adapter = ?")
		args = append(args, strings.TrimSpace(*body.Adapter))
	}
	if body.BaseURL != nil {
		sets = append(sets, "base_url = ?")
		args = append(args, strings.TrimSpace(*body.BaseURL))
	}
	if body.ClearAPIKey {
		sets = append(sets, "api_key = ''")
	} else if body.APIKey != nil {
		trimmedKey := strings.TrimSpace(*body.APIKey)
		if trimmedKey != "" && trimmedKey != security.Mask {
			sealedKey, sealErr := s.Store.SealSecret(trimmedKey)
			if sealErr != nil {
				writeInternalError(w, r, "api", sealErr)
				return
			}
			sets = append(sets, "api_key = ?")
			args = append(args, sealedKey)
		}
	}
	if body.Config != nil {
		oldCfg := map[string]any{}
		if existing, loadErr := s.loadSupplierRow(r.Context(), id); loadErr == nil {
			oldCfg = suppliers.ParseJSONMap(existing.ConfigJSON)
		}
		mergedCfg := security.MergeConfig(oldCfg, body.Config)
		cfgJSON, _ := json.Marshal(mergedCfg)
		sealedCfg, sealErr := s.Store.SealSupplierConfig(string(cfgJSON))
		if sealErr != nil {
			writeInternalError(w, r, "api", sealErr)
			return
		}
		sets = append(sets, "config_json = ?")
		args = append(args, sealedCfg)
	}
	if body.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, boolToInt(*body.Enabled))
	}
	args = append(args, id)

	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE suppliers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	list, _ := s.querySuppliers(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleDeleteSupplier(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	force := parseQueryBoolPtr(r, "force")
	var affectedProductIDs []int64
	if force == nil || !*force {
		var cnt int
		if qErr := s.Store.DB.QueryRowContext(ctx, `
			SELECT COUNT(DISTINCT pid) FROM (
				SELECT id AS pid FROM products WHERE supplier_id = ?
				UNION
				SELECT product_id AS pid FROM product_supplier_bindings WHERE supplier_id = ?
			)
		`, id, id).Scan(&cnt); qErr != nil {
			writeInternalError(w, r, "api", qErr)
			return
		}
		if cnt > 0 {
			writeError(w, http.StatusConflict, fmt.Sprintf("仍有 %d 个商品绑定了此供货商，请先解绑或传 force=true", cnt))
			return
		}
	} else {
		pRows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT DISTINCT pid FROM (
				SELECT id AS pid FROM products WHERE supplier_id = ?
				UNION
				SELECT product_id AS pid FROM product_supplier_bindings WHERE supplier_id = ?
			)
		`, id, id)
		if qErr == nil {
			for pRows.Next() {
				var pid int64
				if pRows.Scan(&pid) == nil && pid > 0 {
					affectedProductIDs = append(affectedProductIDs, pid)
				}
			}
			_ = pRows.Close()
		}
		if _, uErr := s.Store.DB.ExecContext(ctx, `UPDATE products SET supplier_id = NULL, upstream_sku = '' WHERE supplier_id = ?`, id); uErr != nil {
			writeInternalError(w, r, "api", uErr)
			return
		}
		if _, dErr := s.Store.DB.ExecContext(ctx, `DELETE FROM product_supplier_bindings WHERE supplier_id = ?`, id); dErr != nil {
			writeInternalError(w, r, "api", dErr)
			return
		}
	}
	res, err := s.Store.DB.ExecContext(ctx, `DELETE FROM suppliers WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	for _, pid := range affectedProductIDs {
		if syncErr := s.Store.SyncPrimaryBindingToProduct(ctx, pid); syncErr != nil {
			slog.Warn("sync primary binding after force supplier delete failed", "product_id", pid, "supplier_id", id, "error", syncErr)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestSupplier(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	ctx := r.Context()
	sup, err := s.loadSupplierRow(ctx, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	adp, err := suppliers.BuildAdapter(sup, s.SupplierOpts...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	bal, err := adp.Test(ctx)
	nowStr := db.FormatUTCTime(db.NowUTC())
	if err != nil {
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE suppliers SET last_status = 'error', last_error = ?, last_checked_at = ?, updated_at = ? WHERE id = ?`, err.Error(), nowStr, nowStr, id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	status := "ok"
	if !bal.OK {
		status = "error"
	}
	_, _ = s.Store.DB.ExecContext(ctx, `
		UPDATE suppliers SET last_status = ?, last_error = ?, last_balance = ?, balance_currency = ?, last_checked_at = ?, updated_at = ? WHERE id = ?
	`, status, bal.Error, bal.Amount, bal.Currency, nowStr, nowStr, id)
	writeJSON(w, http.StatusOK, bal)
}

type catalogItemDTO struct {
	types.UpstreamProduct
	SupplierID   int64  `json:"supplier_id,omitempty"`
	SupplierName string `json:"supplier_name,omitempty"`
}

func filterCatalogProducts(products []types.UpstreamProduct, q string, limit int, supID int64, supName string) []catalogItemDTO {
	qLower := strings.ToLower(strings.TrimSpace(q))
	out := make([]catalogItemDTO, 0, len(products))
	for _, p := range products {
		if qLower != "" {
			if !strings.Contains(strings.ToLower(p.Name), qLower) &&
				!strings.Contains(strings.ToLower(p.SKU), qLower) &&
				!strings.Contains(strings.ToLower(p.DeliveryType), qLower) &&
				!strings.Contains(strings.ToLower(p.Description), qLower) &&
				!strings.Contains(strings.ToLower(p.Category), qLower) &&
				!strings.Contains(strings.ToLower(supName), qLower) {
				continue
			}
		}
		out = append(out, catalogItemDTO{
			UpstreamProduct: p,
			SupplierID:      supID,
			SupplierName:    supName,
		})
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (s *Server) handleAllSuppliersCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	includeDisabled := false
	if v := parseQueryBoolPtr(r, "include_disabled"); v != nil {
		includeDisabled = *v
	}
	where := "WHERE enabled = 1"
	if includeDisabled {
		where = ""
	}
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled,
		       last_status, last_error, last_balance, balance_currency, last_checked_at
		FROM suppliers `+where+` ORDER BY id ASC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	var sups []*db.Supplier
	for rows.Next() {
		var (
			sup     db.Supplier
			lastBal sql.NullFloat64
			lastChk sql.NullString
		)
		if scanErr := rows.Scan(
			&sup.ID, &sup.Name, &sup.Adapter, &sup.BaseURL, &sup.APIKey, &sup.ConfigJSON, &sup.Enabled,
			&sup.LastStatus, &sup.LastError, &lastBal, &sup.BalanceCurrency, &lastChk,
		); scanErr != nil {
			continue
		}
		if openedKey, decErr := s.Store.OpenSecret(sup.APIKey); decErr == nil {
			sup.APIKey = openedKey
		} else {
			slog.Warn("decrypt supplier api_key failed", "supplier_id", sup.ID, "error", decErr)
			continue
		}
		if openedCfg, decErr := s.Store.OpenSupplierConfig(sup.ConfigJSON); decErr == nil {
			sup.ConfigJSON = openedCfg
		} else {
			slog.Warn("decrypt supplier config_json failed", "supplier_id", sup.ID, "error", decErr)
			continue
		}
		if lastBal.Valid {
			v := lastBal.Float64
			sup.LastBalance = &v
		}
		sup.LastCheckedAt, _ = db.ParseNullUTCTime(lastChk)
		sups = append(sups, &sup)
	}
	_ = rows.Close()

	q := r.URL.Query().Get("q")
	limit := parseQueryInt(r, "limit", 0)
	allItems := make([]catalogItemDTO, 0)
	errs := make([]string, 0)
	catSuppliers := 0
	totalAll := 0

	for _, sup := range sups {
		adp, adpErr := suppliers.BuildAdapter(sup, s.SupplierOpts...)
		if adpErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", sup.Name, adpErr))
			continue
		}
		if !adp.Capabilities().Catalog {
			continue
		}
		catSuppliers++
		prods, listErr := adp.ListProducts(ctx)
		if listErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", sup.Name, listErr))
			continue
		}
		totalAll += len(prods)
		allItems = append(allItems, filterCatalogProducts(prods, q, 0, sup.ID, sup.Name)...)
	}
	if limit > 0 && len(allItems) > limit {
		allItems = allItems[:limit]
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"supported":      catSuppliers > 0,
		"items":          allItems,
		"products":       allItems,
		"total":          len(allItems),
		"total_all":      totalAll,
		"supplier_count": catSuppliers,
		"errors":         errs,
		"fetched_at":     db.FormatUTCTime(db.NowUTC()),
	})
}

func (s *Server) handleSupplierCatalog(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	sup, err := s.loadSupplierRow(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	adp, err := suppliers.BuildAdapter(sup, s.SupplierOpts...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !adp.Capabilities().Catalog {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            false,
			"supported":     false,
			"items":         []catalogItemDTO{},
			"products":      []catalogItemDTO{},
			"total":         0,
			"total_all":     0,
			"supplier_id":   sup.ID,
			"supplier_name": sup.Name,
			"error":         "该供货商未配置商品目录接口 (catalog.path)",
		})
		return
	}
	products, err := adp.ListProducts(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if products == nil {
		products = []types.UpstreamProduct{}
	}
	q := r.URL.Query().Get("q")
	limit := parseQueryInt(r, "limit", 0)
	items := filterCatalogProducts(products, q, limit, sup.ID, sup.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"supported":     true,
		"items":         items,
		"products":      items,
		"total":         len(items),
		"total_all":     len(products),
		"supplier_id":   sup.ID,
		"supplier_name": sup.Name,
		"fetched_at":    db.FormatUTCTime(db.NowUTC()),
	})
}

func (s *Server) handleSupplierProduct(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	sku := strings.TrimSpace(r.URL.Query().Get("sku"))
	if sku == "" {
		rawSKU := strings.TrimSpace(chi.URLParam(r, "*"))
		sku = rawSKU
		// Only unescape when RawPath was preserved (e.g. encoded slashes %2F);
		// otherwise net/http has already unescaped r.URL.Path once and a second unescape would corrupt literal %XX SKUs.
		if r.URL.RawPath != "" && rawSKU != "" {
			if unescaped, uErr := url.PathUnescape(rawSKU); uErr == nil && strings.TrimSpace(unescaped) != "" {
				sku = strings.TrimSpace(unescaped)
			}
		}
	}
	if sku == "" {
		writeError(w, http.StatusBadRequest, "缺少商品 SKU")
		return
	}
	sup, err := s.loadSupplierRow(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	adp, err := suppliers.BuildAdapter(sup, s.SupplierOpts...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prod, err := adp.GetProduct(r.Context(), sku)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	resp := struct {
		*types.UpstreamProduct
		SupplierID      int64          `json:"supplier_id"`
		SupplierName    string         `json:"supplier_name"`
		DeliveryProfile map[string]any `json:"delivery_profile,omitempty"`
	}{
		UpstreamProduct: prod,
		SupplierID:      sup.ID,
		SupplierName:    sup.Name,
	}
	if gh, ok := adp.(*suppliers.GenericHTTPAdapter); ok {
		resp.DeliveryProfile = gh.DeliveryProfile()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSupplierOrders(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	limit := parseQueryInt(r, "limit", 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	sup, err := s.loadSupplierRow(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	adp, err := suppliers.BuildAdapter(sup, s.SupplierOpts...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hist, ok := adp.(suppliers.OrderHistoryProvider)
	if !ok {
		writeError(w, http.StatusNotImplemented, "该供货商适配器不支持订单历史查询")
		return
	}
	orders, err := hist.ListOrders(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"orders": orders,
	})
}

func (s *Server) handleReconcileSupplierOrders(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的供货商 ID")
		return
	}
	var body struct {
		FXRate *float64 `json:"fx_rate"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	sup, err := s.loadSupplierRow(ctx, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "供货商不存在")
		return
	}
	fxOverride := 0.0
	if body.FXRate != nil && *body.FXRate > 0 {
		fxOverride = *body.FXRate
	}
	res, err := suppliers.ReconcileSupplierOrders(ctx, s.Store, sup, fxOverride, s.SupplierOpts...)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "supplier.reconcile", fmt.Sprintf("供货商 #%d (%s) 对账订单 %d 笔，更新商品成本 %d 个", sup.ID, sup.Name, res.OrdersReconciled, res.ProductsUpdated))
	writeJSON(w, http.StatusOK, res)
}
