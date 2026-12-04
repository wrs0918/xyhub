package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type itemDTO struct {
	ID              int64    `json:"id"`
	ItemID          string   `json:"item_id"`
	AccountID       int64    `json:"account_id"`
	AccountNickname string   `json:"account_nickname,omitempty"`
	ProductID       *int64   `json:"product_id"`
	ProductName     *string  `json:"product_name"`
	Title           string   `json:"title"`
	Description     string   `json:"description"`
	PriceCNY        float64  `json:"price_cny"`
	Quantity        int      `json:"quantity"`
	Status          string   `json:"status"`
	CategoryID      string   `json:"category_id,omitempty"`
	ImageURLs       []string `json:"image_urls"`
	VideoURL        *string  `json:"video_url"`
	WantCount       int      `json:"want_count"`
	ViewCount       int      `json:"view_count"`
	PolishedAt      *string  `json:"polished_at"`
	SyncedAt        *string  `json:"synced_at"`
}

func (s *Server) handleItemsSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	kw := strings.TrimSpace(r.URL.Query().Get("keyword"))

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "account_id = ?")
		args = append(args, *accID)
	}
	if kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, "(title LIKE ? OR item_id LIKE ?)")
		args = append(args, like, like)
	}

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT status, product_id IS NULL AS is_unbound, COUNT(*)
		FROM platform_items
		WHERE `+strings.Join(conds, " AND ")+`
		GROUP BY status, product_id IS NULL
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	summary := map[string]int{
		"all":            0,
		"online":         0,
		"auditing":       0,
		"offline":        0,
		"sold":           0,
		"draft":          0,
		"deleted":        0,
		"unbound_online": 0,
		"unbound_all":    0,
	}
	for rows.Next() {
		var status string
		var isUnbound bool
		var cnt int
		if rows.Scan(&status, &isUnbound, &cnt) != nil {
			continue
		}
		if status == "deleted" {
			summary["deleted"] += cnt
			continue
		}
		summary["all"] += cnt
		if _, ok := summary[status]; ok {
			summary[status] += cnt
		}
		if isUnbound && status != "sold" {
			summary["unbound_all"] += cnt
			if status == "online" {
				summary["unbound_online"] += cnt
			}
		}
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	prodID := parseQueryInt64Ptr(r, "product_id")
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	kw := strings.TrimSpace(r.URL.Query().Get("keyword"))
	if kw == "" {
		kw = strings.TrimSpace(r.URL.Query().Get("q"))
	}
	unboundOnly := parseQueryBoolPtr(r, "unbound_only")

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "pi.account_id = ?")
		args = append(args, *accID)
	}
	if prodID != nil {
		conds = append(conds, "pi.product_id = ?")
		args = append(args, *prodID)
	}
	if status == "deleted" {
		conds = append(conds, "pi.status = 'deleted'")
	} else if status != "" && status != "all" {
		conds = append(conds, "pi.status = ?")
		args = append(args, status)
	} else {
		conds = append(conds, "pi.status != 'deleted'")
	}
	if kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, "(pi.title LIKE ? OR pi.item_id LIKE ?)")
		args = append(args, like, like)
	}
	if unboundOnly != nil && *unboundOnly {
		conds = append(conds, "pi.product_id IS NULL")
	}

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT pi.id, pi.item_id, pi.account_id, COALESCE(a.nickname, ''), pi.product_id, p.name,
		       pi.title, pi.description, pi.price_cny, pi.quantity, pi.status, pi.category_id,
		       pi.image_urls_json, pi.video_url, pi.want_count, pi.view_count, pi.polished_at, pi.synced_at
		FROM platform_items pi
		LEFT JOIN accounts a ON a.id = pi.account_id
		LEFT JOIN products p ON p.id = pi.product_id
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY pi.updated_at DESC, pi.id DESC
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	out := []itemDTO{}
	for rows.Next() {
		var (
			it         itemDTO
			pID        sql.NullInt64
			pName      sql.NullString
			imgJSON    string
			videoURL   sql.NullString
			polishedAt sql.NullString
			syncedAt   sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.ItemID, &it.AccountID, &it.AccountNickname, &pID, &pName,
			&it.Title, &it.Description, &it.PriceCNY, &it.Quantity, &it.Status, &it.CategoryID,
			&imgJSON, &videoURL, &it.WantCount, &it.ViewCount, &polishedAt, &syncedAt,
		); err != nil {
			continue
		}
		if pID.Valid {
			v := pID.Int64
			it.ProductID = &v
		}
		if pName.Valid && pName.String != "" {
			v := pName.String
			it.ProductName = &v
		}
		it.ImageURLs = []string{}
		_ = json.Unmarshal([]byte(imgJSON), &it.ImageURLs)
		it.VideoURL = nullStrPtr(videoURL.String)
		it.PolishedAt = nullStrPtr(polishedAt.String)
		it.SyncedAt = nullStrPtr(syncedAt.String)
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSyncAccountItems(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	_ = decodeJSON(r, &body)
	if body.Status == "" {
		body.Status = "all"
	}

	res, err := xianyu.SyncAccountItems(r.Context(), s.Store, s.RiskGuard, id, body.Status, 20, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "items.sync", fmt.Sprintf("账号 #%d 同步商品 %d 条", id, res.Synced))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       res.OK,
		"synced":   res.Synced,
		"online":   res.Online,
		"auditing": res.Auditing,
		"offline":  res.Offline,
		"sold":     res.Sold,
		"message":  res.Message,
	})
}

func (s *Server) resolveItemAccount(ctx context.Context, itemID string, hintAccountID *int64) (int64, string, error) {
	if hintAccountID != nil && *hintAccountID > 0 {
		cookie, err := s.getAccountCookie(ctx, *hintAccountID)
		return *hintAccountID, cookie, err
	}
	var accID int64
	err := s.Store.DB.QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? LIMIT 1`, itemID).Scan(&accID)
	if err != nil {
		return 0, "", fmt.Errorf("未找到商品 %s 对应的账号", itemID)
	}
	cookie, err := s.getAccountCookie(ctx, accID)
	return accID, cookie, err
}

func (s *Server) handleEditItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	var body struct {
		AccountID   *int64   `json:"account_id"`
		PriceCNY    *float64 `json:"price_cny"`
		Quantity    *int     `json:"quantity"`
		Title       *string  `json:"title"`
		Description *string  `json:"description"`
		DryRun      bool     `json:"dry_run"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, body.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	diff := map[string]any{}
	if body.PriceCNY != nil {
		diff["price_cny"] = *body.PriceCNY
	}
	if body.Quantity != nil {
		diff["quantity"] = *body.Quantity
	}
	if body.Title != nil {
		diff["title"] = *body.Title
	}
	if body.Description != nil {
		diff["description"] = *body.Description
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"dry_run": true,
			"diff":    diff,
			"message": "试运行预览（未提交修改到闲鱼）",
		})
		return
	}

	res := xianyu.EditOnlineItem(ctx, cookie, itemID, &xianyu.ItemEditParams{
		PriceCNY:    body.PriceCNY,
		Quantity:    body.Quantity,
		Title:       body.Title,
		Description: body.Description,
	}, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}

	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	if body.PriceCNY != nil {
		sets = append(sets, "price_cny = ?")
		args = append(args, *body.PriceCNY)
	}
	if body.Quantity != nil {
		sets = append(sets, "quantity = ?")
		args = append(args, *body.Quantity)
	}
	if body.Title != nil {
		sets = append(sets, "title = ?")
		args = append(args, *body.Title)
	}
	if body.Description != nil {
		sets = append(sets, "description = ?")
		args = append(args, *body.Description)
	}
	args = append(args, itemID, accID)
	_, _ = s.Store.DB.ExecContext(ctx, "UPDATE platform_items SET "+strings.Join(sets, ", ")+" WHERE item_id = ? AND account_id = ?", args...)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"dry_run": false,
		"diff":    diff,
		"message": res.Message,
	})
}

func (s *Server) handleShelveItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	var body struct {
		AccountID *int64 `json:"account_id"`
	}
	_ = decodeJSON(r, &body)
	ctx := r.Context()
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, body.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	res := xianyu.ShelveItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'online', updated_at = ? WHERE item_id = ? AND account_id = ?`, db.FormatUTCTime(db.NowUTC()), itemID, accID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "online", "message": res.Message})
}

func (s *Server) handleUnshelveItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	var body struct {
		AccountID *int64 `json:"account_id"`
	}
	_ = decodeJSON(r, &body)
	ctx := r.Context()
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, body.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	res := xianyu.UnshelveItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'offline', updated_at = ? WHERE item_id = ? AND account_id = ?`, db.FormatUTCTime(db.NowUTC()), itemID, accID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "offline", "message": res.Message})
}

func (s *Server) handlePolishItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	var body struct {
		AccountID *int64 `json:"account_id"`
	}
	_ = decodeJSON(r, &body)
	ctx := r.Context()
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, body.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	res := xianyu.PolishItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, nowStr, itemID, accID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": res.Message})
}

func (s *Server) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	accIDPtr := parseQueryInt64Ptr(r, "account_id")
	ctx := r.Context()
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, accIDPtr)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	res := xianyu.DeleteItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'deleted', updated_at = ? WHERE item_id = ? AND account_id = ?`, db.FormatUTCTime(db.NowUTC()), itemID, accID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": res.Message})
}

func (s *Server) handleBindItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	var body struct {
		ProductID *int64 `json:"product_id"`
		AccountID *int64 `json:"account_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ctx := r.Context()
	nowStr := db.FormatUTCTime(db.NowUTC())
	var err error
	if body.AccountID != nil && *body.AccountID > 0 {
		_, err = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET product_id = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, body.ProductID, nowStr, itemID, *body.AccountID)
	} else {
		_, err = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET product_id = ?, updated_at = ? WHERE item_id = ?`, body.ProductID, nowStr, itemID)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"item_id":    itemID,
		"product_id": body.ProductID,
	})
}
