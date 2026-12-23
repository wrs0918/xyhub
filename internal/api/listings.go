package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type listingDTO struct {
	ID              int64          `json:"id"`
	AccountID       int64          `json:"account_id"`
	ProductID       *int64         `json:"product_id"`
	Title           string         `json:"title"`
	Description     string         `json:"description"`
	PriceCNY        float64        `json:"price_cny"`
	Price           float64        `json:"price"`
	Quantity        int            `json:"quantity"`
	CategoryID      string         `json:"category_id"`
	CategoryName    string         `json:"category_name"`
	Address         map[string]any `json:"address"`
	ImagePaths      []string       `json:"image_paths"`
	VideoPath       *string        `json:"video_path"`
	Status          string         `json:"status"`
	IsPreset        bool           `json:"is_preset"`
	SourceListingID *int64         `json:"source_listing_id"`
	PlatformItemID  *string        `json:"platform_item_id"`
	LastError       *string        `json:"last_error"`
	PresetStats     map[string]int `json:"preset_stats,omitempty"`
	CreatedAt       string         `json:"created_at"`
	UpdatedAt       string         `json:"updated_at"`
}

func (s *Server) queryListings(ctx context.Context, singleID *int64) ([]listingDTO, error) {
	where := ""
	args := []any{}
	if singleID != nil {
		where = "WHERE id = ?"
		args = append(args, *singleID)
	}
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, account_id, product_id, item_id, title, description, price, quantity,
		       category_id, category_name, address_json, image_paths, video_path, status,
		       is_preset, source_listing_id, last_error, created_at, updated_at
		FROM listings
		`+where+`
		ORDER BY id DESC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []listingDTO{}
	for rows.Next() {
		var (
			d          listingDTO
			prodID     sql.NullInt64
			itemID     string
			addrJSON   string
			imgJSON    string
			videoPath  sql.NullString
			sourceID   sql.NullInt64
			lastErr    string
		)
		if err := rows.Scan(
			&d.ID, &d.AccountID, &prodID, &itemID, &d.Title, &d.Description, &d.Price, &d.Quantity,
			&d.CategoryID, &d.CategoryName, &addrJSON, &imgJSON, &videoPath, &d.Status,
			&d.IsPreset, &sourceID, &lastErr, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			continue
		}
		d.PriceCNY = d.Price
		if prodID.Valid {
			v := prodID.Int64
			d.ProductID = &v
		}
		if sourceID.Valid {
			v := sourceID.Int64
			d.SourceListingID = &v
		}
		d.PlatformItemID = nullStrPtr(itemID)
		d.LastError = nullStrPtr(lastErr)
		d.VideoPath = nullStrPtr(videoPath.String)
		d.Address = map[string]any{}
		_ = json.Unmarshal([]byte(addrJSON), &d.Address)
		d.ImagePaths = []string{}
		_ = json.Unmarshal([]byte(imgJSON), &d.ImagePaths)
		out = append(out, d)
	}

	// Populate published_count for preset templates from cloned child listings.
	pubCounts := map[int64]int{}
	if cntRows, cntErr := s.Store.Reader().QueryContext(ctx, `
		SELECT source_listing_id, COUNT(*)
		FROM listings
		WHERE source_listing_id IS NOT NULL AND status = 'published'
		GROUP BY source_listing_id
	`); cntErr == nil {
		for cntRows.Next() {
			var srcID int64
			var cnt int
			if cntRows.Scan(&srcID, &cnt) == nil {
				pubCounts[srcID] = cnt
			}
		}
		_ = cntRows.Close()
	}
	for i := range out {
		if out[i].IsPreset || out[i].Status == "preset" {
			out[i].PresetStats = map[string]int{
				"published_count": pubCounts[out[i].ID],
			}
		}
	}
	return out, nil
}

func (s *Server) handleListListings(w http.ResponseWriter, r *http.Request) {
	list, err := s.queryListings(r.Context(), nil)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateListing(w http.ResponseWriter, r *http.Request) {
	s.createListingCommon(w, r, nil)
}

func (s *Server) handleCreateProductListing(w http.ResponseWriter, r *http.Request) {
	pid, err := parsePathInt64(r, "id")
	if err != nil || pid <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	s.createListingCommon(w, r, &pid)
}

func (s *Server) createListingCommon(w http.ResponseWriter, r *http.Request, forcedProductID *int64) {
	var body struct {
		AccountID   int64          `json:"account_id"`
		ProductID   *int64         `json:"product_id"`
		Title       string         `json:"title"`
		Description string         `json:"description"`
		PriceCNY    float64        `json:"price_cny"`
		Price       float64        `json:"price"`
		Quantity    int            `json:"quantity"`
		CategoryID  string         `json:"category_id"`
		Address     map[string]any `json:"address"`
		ImagePaths  []string       `json:"image_paths"`
		VideoPath   *string        `json:"video_path"`
		IsPreset    bool           `json:"is_preset"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if forcedProductID != nil {
		body.ProductID = forcedProductID
	}
	if strings.TrimSpace(body.Title) == "" {
		writeError(w, http.StatusBadRequest, "标题不能为空")
		return
	}
	price := body.PriceCNY
	if price <= 0 {
		price = body.Price
	}
	qty := body.Quantity
	if qty <= 0 {
		qty = 1
	}
	status := "draft"
	if body.IsPreset {
		status = "preset"
	}
	addrJSON, _ := json.Marshal(body.Address)
	if body.Address == nil {
		addrJSON = []byte("{}")
	}
	imgJSON, _ := json.Marshal(body.ImagePaths)
	if body.ImagePaths == nil {
		imgJSON = []byte("[]")
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO listings (
			product_id, account_id, item_id, title, description, price, quantity,
			category_id, category_name, address_json, image_paths, video_path,
			shipping_method, status, is_preset, last_error, version, created_at, updated_at
		) VALUES (?, ?, '', ?, ?, ?, ?, ?, '', ?, ?, ?, 'none', ?, ?, '', 1, ?, ?)
	`, body.ProductID, body.AccountID, strings.TrimSpace(body.Title), body.Description, price, qty,
		body.CategoryID, string(addrJSON), string(imgJSON), body.VideoPath, status, boolToInt(body.IsPreset), nowStr, nowStr,
	)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, _ := res.LastInsertId()
	list, _ := s.queryListings(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handlePatchListing(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的草稿 ID")
		return
	}
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	for _, k := range []string{"title", "description", "category_id", "category_name", "status"} {
		if v, ok := raw[k]; ok && v != nil {
			sets = append(sets, k+" = ?")
			args = append(args, fmt.Sprint(v))
		}
	}
	if v, ok := raw["price_cny"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "price = ?")
			args = append(args, f)
		}
	} else if v, ok := raw["price"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "price = ?")
			args = append(args, f)
		}
	}
	if v, ok := raw["quantity"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "quantity = ?")
			args = append(args, int(f))
		}
	}
	if v, ok := raw["account_id"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "account_id = ?")
			args = append(args, int64(f))
		}
	}
	if v, ok := raw["product_id"]; ok {
		if v == nil {
			sets = append(sets, "product_id = NULL")
		} else if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "product_id = ?")
			args = append(args, int64(f))
		}
	}
	if v, ok := raw["address"]; ok && v != nil {
		b, _ := json.Marshal(v)
		sets = append(sets, "address_json = ?")
		args = append(args, string(b))
	}
	if v, ok := raw["image_paths"]; ok && v != nil {
		b, _ := json.Marshal(v)
		sets = append(sets, "image_paths = ?")
		args = append(args, string(b))
	}
	if v, ok := raw["video_path"]; ok {
		if v == nil {
			sets = append(sets, "video_path = NULL")
		} else {
			sets = append(sets, "video_path = ?")
			args = append(args, fmt.Sprint(v))
		}
	}
	if v, ok := raw["is_preset"]; ok {
		if b, ok := v.(bool); ok {
			sets = append(sets, "is_preset = ?")
			args = append(args, boolToInt(b))
			if b {
				if _, hasStatus := raw["status"]; !hasStatus {
					sets = append(sets, "status = 'preset'")
				}
			}
		}
	}
	args = append(args, id)
	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE listings SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "草稿不存在")
		return
	}
	list, _ := s.queryListings(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleDeleteListing(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的草稿 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `DELETE FROM listings WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "草稿不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleApproveListing(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的草稿 ID")
		return
	}
	_, err = s.Store.DB.ExecContext(r.Context(), `UPDATE listings SET status = 'approved', updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	list, _ := s.queryListings(r.Context(), &id)
	if len(list) == 0 {
		writeError(w, http.StatusNotFound, "草稿不存在")
		return
	}
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handlePublishListing(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的草稿 ID")
		return
	}
	var body struct {
		DryRun         bool   `json:"dry_run"`
		AccountID      *int64 `json:"account_id"`
		AllowDuplicate bool   `json:"allow_duplicate"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	list, err := s.queryListings(ctx, &id)
	if err != nil || len(list) == 0 {
		writeError(w, http.StatusNotFound, "草稿不存在")
		return
	}
	l := list[0]
	targetAccID := l.AccountID
	if body.AccountID != nil && *body.AccountID > 0 {
		targetAccID = *body.AccountID
	}

	var sellerType string
	_ = s.Store.Reader().QueryRowContext(ctx, `SELECT seller_type FROM accounts WHERE id = ?`, targetAccID).Scan(&sellerType)

	effectiveQty := l.Quantity
	if effectiveQty <= 0 {
		effectiveQty = 1
	}
	qtyAdjusted := false
	if sellerType != "fish_shop" && effectiveQty > 1 {
		effectiveQty = 1
		qtyAdjusted = true
	}

	isPresetTemplate := l.IsPreset || l.Status == "preset"
	if isPresetTemplate && !body.AllowDuplicate {
		var dupItemID string
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT item_id FROM platform_items
			WHERE account_id = ? AND status IN ('online', 'auditing') AND TRIM(title) = ?
			LIMIT 1
		`, targetAccID, strings.TrimSpace(l.Title)).Scan(&dupItemID)
		if dupItemID != "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               false,
				"dry_run":          body.DryRun,
				"preset_id":        l.ID,
				"account_id":       targetAccID,
				"status":           "duplicate",
				"platform_item_id": dupItemID,
				"message":          fmt.Sprintf("该账号已有同名在售/审核中宝贝（ID: %s），如需重复铺货请勾选「允许重复上架」", dupItemID),
			})
			return
		}
	}

	preview := map[string]any{
		"listing_id":         l.ID,
		"account_id":         targetAccID,
		"title":              l.Title,
		"price_cny":          l.PriceCNY,
		"quantity":           l.Quantity,
		"effective_quantity": effectiveQty,
		"quantity_adjusted":  qtyAdjusted,
		"category_id":        l.CategoryID,
		"images":             l.ImagePaths,
	}
	if body.DryRun {
		dryMsg := "发布试运行预览成功（未提交到闲鱼）"
		if qtyAdjusted {
			dryMsg = "发布试运行预览成功（当前为闲鱼个人号，正式上架将自动按库存 1 件提交）"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"dry_run":            true,
			"preset_id":          l.ID,
			"account_id":         targetAccID,
			"status":             "dry_run",
			"effective_quantity": effectiveQty,
			"quantity_adjusted":  qtyAdjusted,
			"preview":            preview,
			"message":            dryMsg,
		})
		return
	}

	ocrCfg := compliance.LoadImageOCRConfig(ctx, s.Store, s.loadComplianceFallbackAI(ctx))
	if ocrCfg.Enabled {
		failOCR := func(reason string) {
			cleanReason := strings.TrimSpace(reason)
			if cleanReason == "" {
				cleanReason = "未通过主图 OCR 合规扫描"
			}
			errMsg := "主图 OCR 合规拦截：" + cleanReason
			if !isPresetTemplate {
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ?`, errMsg, db.FormatUTCTime(db.NowUTC()), id)
			}
			writeError(w, http.StatusBadRequest, errMsg)
		}
		if !ocrCfg.IsConfigured() {
			failOCR("已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口")
			return
		}
		staticRoot := "data"
		if s.Cfg != nil && strings.TrimSpace(s.Cfg.DataDir) != "" {
			staticRoot = s.Cfg.DataDir
		}
		for _, imgPath := range l.ImagePaths {
			ocrRes, ocrErr := compliance.ScanImageFileOrURLWithOCR(ctx, s.Store, ocrCfg, staticRoot, imgPath)
			if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
				reason := strings.TrimSpace(ocrRes.Reason)
				if reason == "" && ocrErr != nil {
					reason = ocrErr.Error()
				}
				failOCR(reason)
				return
			}
		}
	}

	cookie, err := s.getAccountCookie(ctx, targetAccID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var videos []xianyu.VideoUploadInput
	if l.VideoPath != nil && strings.TrimSpace(*l.VideoPath) != "" {
		videos = append(videos, xianyu.VideoUploadInput{Path: strings.TrimSpace(*l.VideoPath)})
	}
	pubRes := xianyu.PublishItem(ctx, cookie, xianyu.PublishInput{
		Title:        l.Title,
		Description:  l.Description,
		PriceCNY:     l.PriceCNY,
		Quantity:     l.Quantity,
		CategoryID:   l.CategoryID,
		CategoryName: l.CategoryName,
		Address:      l.Address,
		ImagePaths:   l.ImagePaths,
		Videos:       videos,
		StaticRoot:   s.Cfg.DataDir,
	}, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, targetAccID),
	})

	finalQty := pubRes.EffectiveQuantity
	if finalQty <= 0 {
		finalQty = effectiveQty
	}
	finalQtyAdjusted := pubRes.QuantityAdjusted || qtyAdjusted
	nowStr := db.FormatUTCTime(db.NowUTC())

	addrJSON, _ := json.Marshal(l.Address)
	if l.Address == nil {
		addrJSON = []byte("{}")
	}
	imgJSON, _ := json.Marshal(l.ImagePaths)
	if l.ImagePaths == nil {
		imgJSON = []byte("[]")
	}

	resultListingID := l.ID
	if isPresetTemplate {
		childStatus := "published"
		childItemID := pubRes.ItemID
		var childPublishedAt any = nowStr
		childErr := ""
		if !pubRes.Success {
			childStatus = "failed"
			childItemID = ""
			childPublishedAt = nil
			childErr = pubRes.Message
		}
		if res, insErr := s.Store.DB.ExecContext(ctx, `
			INSERT INTO listings (
				product_id, account_id, item_id, title, description, price, quantity,
				category_id, category_name, address_json, image_paths, video_path,
				shipping_method, status, is_preset, source_listing_id, published_at,
				last_error, version, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'none', ?, 0, ?, ?, ?, 1, ?, ?)
		`, l.ProductID, targetAccID, childItemID, l.Title, l.Description, l.PriceCNY, finalQty,
			l.CategoryID, l.CategoryName, string(addrJSON), string(imgJSON), l.VideoPath,
			childStatus, l.ID, childPublishedAt, childErr, nowStr, nowStr,
		); insErr == nil {
			if newID, idErr := res.LastInsertId(); idErr == nil && newID > 0 {
				resultListingID = newID
			}
		}
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'preset', last_error = '', updated_at = ? WHERE id = ?`, nowStr, l.ID)
	} else if !pubRes.Success {
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ?`, pubRes.Message, nowStr, id)
	} else {
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'published', item_id = ?, quantity = ?, published_at = ?, last_error = '', updated_at = ? WHERE id = ?`, pubRes.ItemID, finalQty, nowStr, nowStr, id)
	}

	if !pubRes.Success {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 false,
			"dry_run":            false,
			"preset_id":          l.ID,
			"listing_id":         resultListingID,
			"account_id":         targetAccID,
			"status":             "failed",
			"effective_quantity": finalQty,
			"quantity_adjusted":  finalQtyAdjusted,
			"message":            pubRes.Message,
		})
		return
	}

	if pubRes.ItemID != "" {
		videoURL := ""
		if l.VideoPath != nil {
			videoURL = strings.TrimSpace(*l.VideoPath)
		}
		_, _ = s.Store.DB.ExecContext(ctx, `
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
		`, targetAccID, l.ProductID, pubRes.ItemID, l.Title, l.Description, l.PriceCNY, finalQty,
			l.CategoryID, string(imgJSON), videoURL, nowStr, nowStr, nowStr,
		)
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "listing.publish", fmt.Sprintf("发布商品 %s -> %s", l.Title, pubRes.ItemID))

	pubMsg := pubRes.Message
	if strings.TrimSpace(pubMsg) == "" {
		pubMsg = "发布成功"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"dry_run":            false,
		"preset_id":          l.ID,
		"listing_id":         resultListingID,
		"account_id":         targetAccID,
		"status":             "published",
		"platform_item_id":   pubRes.ItemID,
		"effective_quantity": finalQty,
		"quantity_adjusted":  finalQtyAdjusted,
		"message":            pubMsg,
	})
}
