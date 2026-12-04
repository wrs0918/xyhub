package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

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
	return out, nil
}

func (s *Server) handleListListings(w http.ResponseWriter, r *http.Request) {
	list, err := s.queryListings(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
	args = append(args, id)
	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE listings SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
		writeError(w, http.StatusInternalServerError, err.Error())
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

	preview := map[string]any{
		"listing_id":  l.ID,
		"account_id":  targetAccID,
		"title":       l.Title,
		"price_cny":   l.PriceCNY,
		"quantity":    l.Quantity,
		"category_id": l.CategoryID,
		"images":      l.ImagePaths,
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"dry_run":    true,
			"preset_id":  l.ID,
			"account_id": targetAccID,
			"status":     "dry_run",
			"preview":    preview,
			"message":    "发布试运行预览成功（未提交到闲鱼）",
		})
		return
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

	nowStr := db.FormatUTCTime(db.NowUTC())
	if !pubRes.Success {
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ?`, pubRes.Message, nowStr, id)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"dry_run":    false,
			"preset_id":  l.ID,
			"account_id": targetAccID,
			"status":     "failed",
			"message":    pubRes.Message,
		})
		return
	}

	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE listings SET status = 'published', item_id = ?, published_at = ?, last_error = '', updated_at = ? WHERE id = ?`, pubRes.ItemID, nowStr, nowStr, id)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "listing.publish", fmt.Sprintf("发布商品 %s -> %s", l.Title, pubRes.ItemID))

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"dry_run":          false,
		"preset_id":        l.ID,
		"account_id":       targetAccID,
		"listing_id":       l.ID,
		"status":           "published",
		"platform_item_id": pubRes.ItemID,
		"message":          "发布成功",
	})
}
