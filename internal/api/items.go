package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	ExposureCount    int      `json:"exposure_count"`
	PolishedAt       *string  `json:"polished_at"`
	LastCoreEditAt            *string  `json:"last_core_edit_at"`
	CooldownDaysLeft          int      `json:"cooldown_days_left"`
	RemovedAt                 *string  `json:"removed_at,omitempty"`
	RemovedReason             string   `json:"removed_reason,omitempty"`
	RemovedSuspectedViolation bool     `json:"removed_suspected_violation,omitempty"`
	SyncedAt                  *string  `json:"synced_at"`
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

func (s *Server) coreEditCooldownDays(ctx context.Context) int {
	days := 7
	if raw, found, _ := s.Store.GetSetting(ctx, "core_edit_cooldown_days", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 0 && n <= 30 {
			days = n
		}
	}
	return days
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

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT status, product_id IS NULL AS is_unbound, COUNT(*)
		FROM platform_items
		WHERE `+strings.Join(conds, " AND ")+`
		GROUP BY status, product_id IS NULL
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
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
		"archived":       0,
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
		if status == "archived" {
			summary["archived"] += cnt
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
	_ = db.EnsurePhase2Migrations(ctx, s.Store.DB)
	_ = db.EnsureAutopilotMigrations(ctx, s.Store.DB)
	cooldownDays := s.coreEditCooldownDays(ctx)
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
	} else if status == "archived" {
		conds = append(conds, "pi.status = 'archived'")
	} else if status != "" && status != "all" {
		conds = append(conds, "pi.status = ?")
		args = append(args, status)
	} else {
		conds = append(conds, "pi.status NOT IN ('deleted', 'archived')")
	}
	if kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, "(pi.title LIKE ? OR pi.item_id LIKE ?)")
		args = append(args, like, like)
	}
	if unboundOnly != nil && *unboundOnly {
		conds = append(conds, "pi.product_id IS NULL")
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT pi.id, pi.item_id, pi.account_id, COALESCE(a.nickname, ''), pi.product_id, p.name,
		       pi.title, pi.description, pi.price_cny, pi.quantity, pi.status, pi.category_id,
		       pi.image_urls_json, pi.video_url, pi.want_count, pi.view_count, COALESCE(pi.exposure_count, 0),
		       pi.polished_at, pi.last_core_edit_at, pi.removed_at, COALESCE(pi.removed_reason, ''), COALESCE(pi.removed_suspected_violation, 0), pi.synced_at
		FROM platform_items pi
		LEFT JOIN accounts a ON a.id = pi.account_id
		LEFT JOIN products p ON p.id = pi.product_id
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY pi.updated_at DESC, pi.id DESC
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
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
			videoURL         sql.NullString
			polishedAt       sql.NullString
			lastCoreEdit     sql.NullString
			removedAt        sql.NullString
			removedReason    string
			removedSuspected int
			syncedAt         sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.ItemID, &it.AccountID, &it.AccountNickname, &pID, &pName,
			&it.Title, &it.Description, &it.PriceCNY, &it.Quantity, &it.Status, &it.CategoryID,
			&imgJSON, &videoURL, &it.WantCount, &it.ViewCount, &it.ExposureCount,
			&polishedAt, &lastCoreEdit, &removedAt, &removedReason, &removedSuspected, &syncedAt,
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
		it.LastCoreEditAt, it.CooldownDaysLeft = computeCooldownDaysLeft(lastCoreEdit.String, cooldownDays)
		it.RemovedAt = nullStrPtr(removedAt.String)
		it.RemovedReason = strings.TrimSpace(removedReason)
		it.RemovedSuspectedViolation = removedSuspected != 0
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
	if res.OK && len(res.RemovedItems) > 0 {
		alertTitle, alertBody, alertCount := xianyu.ProbeRemovedItemsAndBuildAlert(r.Context(), s.Store, s.RiskGuard, id, res.RemovedItems)
		if alertCount > 0 && s.NotifySvc != nil {
			nCtx, nCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
			s.NotifySvc.Send(nCtx, "account_risk", alertTitle, alertBody, false)
			nCancel()
		}
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "items.sync", fmt.Sprintf("账号 #%d 同步商品 %d 条", id, res.Synced))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            res.OK,
		"synced":        res.Synced,
		"online":        res.Online,
		"auditing":      res.Auditing,
		"offline":       res.Offline,
		"sold":          res.Sold,
		"deleted":       res.Deleted,
		"removed_items": res.RemovedItems,
		"message":       res.Message,
	})
}

func (s *Server) handleProbeRemovedItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if itemID == "" {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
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
	if s.RiskGuard != nil {
		if rlErr := s.RiskGuard.EnforceAccountRateLimit(ctx, accID, 2*time.Second); rlErr != nil {
			writeError(w, http.StatusTooManyRequests, rlErr.Error())
			return
		}
	}
	reason, suspected := xianyu.InvestigateRemovedItem(ctx, s.Store, accID, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		RiskGuard:      s.RiskGuard,
		AccountDBID:    accID,
		IsWrite:        false,
	})
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"item_id":   itemID,
		"reason":    reason,
		"suspected": suspected,
		"hint":      xianyu.RemovedItemAppealHint,
	})
}

func (s *Server) resolveItemAccount(ctx context.Context, itemID string, hintAccountID *int64) (int64, string, error) {
	if hintAccountID != nil && *hintAccountID > 0 {
		cookie, err := s.getAccountCookie(ctx, *hintAccountID)
		return *hintAccountID, cookie, err
	}
	var accID int64
	err := s.Store.Reader().QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? LIMIT 1`, itemID).Scan(&accID)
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
		Force       bool     `json:"force"`
		Source      string   `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	_ = db.EnsureAutopilotMigrations(ctx, s.Store.DB)
	accID, cookie, err := s.resolveItemAccount(ctx, itemID, body.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	cooldownDays := s.coreEditCooldownDays(ctx)
	isCoreEdit := body.PriceCNY != nil || body.Title != nil || body.Description != nil
	srcLower := strings.ToLower(strings.TrimSpace(body.Source))
	isAutoSource := srcLower == "auto" || srcLower == "autopilot" || srcLower == "mcp"
	var existingCoreEdit sql.NullString
	_ = s.Store.Reader().QueryRowContext(ctx, `SELECT last_core_edit_at FROM platform_items WHERE item_id = ? AND account_id = ? LIMIT 1`, itemID, accID).Scan(&existingCoreEdit)
	lastEditPtr, daysLeft := computeCooldownDaysLeft(existingCoreEdit.String, cooldownDays)

	if !body.DryRun && isCoreEdit && isAutoSource && !body.Force && daysLeft > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":              fmt.Sprintf("该商品距上次核心修改不足 %d 天（冷却剩余 %d 天），已拦截自动修改", cooldownDays, daysLeft),
			"code":               "COOLDOWN_ACTIVE",
			"cooldown_days_left": daysLeft,
			"last_core_edit_at":  lastEditPtr,
		})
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

	_ = db.EnsurePhase2Migrations(ctx, s.Store.DB)
	nowEditStr := db.FormatUTCTime(db.NowUTC())
	sets := []string{"updated_at = ?"}
	args := []any{nowEditStr}
	if body.PriceCNY != nil || body.Title != nil {
		sets = append(sets, "last_core_edit_at = ?")
		args = append(args, nowEditStr)
	}
	if body.PriceCNY != nil {
		sets = append(sets, "price_cny = ?")
		args = append(args, *body.PriceCNY)
		if *body.PriceCNY > 0 && *body.PriceCNY < 900 {
			sets = append(sets, "oos_protected = 0", "pre_oos_price_cny = NULL", "oos_protected_at = NULL")
		}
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

	if body.PriceCNY != nil && *body.PriceCNY > 0 {
		_, _ = s.Store.DB.ExecContext(ctx, `
			UPDATE products
			SET price_ref_cost_cny = upstream_cost_cny
			WHERE id = (SELECT product_id FROM platform_items WHERE item_id = ? AND account_id = ?)
			  AND upstream_cost_cny IS NOT NULL
		`, itemID, accID)
	}
	s.invalidateReadCache()

	respCoreEditPtr := lastEditPtr
	respDaysLeft := daysLeft
	if body.PriceCNY != nil || body.Title != nil {
		respCoreEditPtr = &nowEditStr
		respDaysLeft = cooldownDays
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"dry_run":            false,
		"diff":               diff,
		"last_core_edit_at":  respCoreEditPtr,
		"cooldown_days_left": respDaysLeft,
		"message":            res.Message,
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
	s.invalidateReadCache()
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
	s.invalidateReadCache()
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
	polishStart := time.Now()
	res := xianyu.PolishItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	durMs := time.Since(polishStart).Milliseconds()
	if res.AlreadyPolished {
		nowStr := db.FormatUTCTime(db.NowUTC())
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, nowStr, itemID, accID)
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:   "polish",
			AccountID:  accID,
			TargetID:   itemID,
			Status:     "success",
			Message:    "手动擦亮：今日已擦亮",
			DurationMs: durMs,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "今日已擦亮（闲鱼每天限一次）"})
		return
	}
	if !res.Success {
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:   "polish",
			AccountID:  accID,
			TargetID:   itemID,
			Status:     "failed",
			Message:    "手动擦亮失败：" + res.Message,
			DurationMs: durMs,
		})
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, nowStr, itemID, accID)
	_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
		TaskType:   "polish",
		AccountID:  accID,
		TargetID:   itemID,
		Status:     "success",
		Message:    "手动擦亮成功",
		DurationMs: durMs,
	})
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
	s.invalidateReadCache()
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
		writeInternalError(w, r, "api", err)
		return
	}
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"item_id":    itemID,
		"product_id": body.ProductID,
	})
}

// --------------------------------------------------------------------------- Multi-Spec SKU Mappings (/api/spec-mappings)

type specMappingDTO struct {
	ID              int64  `json:"id"`
	AccountID       int64  `json:"account_id"`
	AccountNickname string `json:"account_nickname,omitempty"`
	PlatformItemID  string `json:"platform_item_id"`
	ItemTitle       string `json:"item_title,omitempty"`
	SpecKeyword     string `json:"spec_keyword"`
	ProductID       int64  `json:"product_id"`
	ProductName     string `json:"product_name,omitempty"`
	SKUCode         string `json:"sku_code,omitempty"`
	Priority        int    `json:"priority"`
	Enabled         bool   `json:"enabled"`
	CreatedAt       string `json:"created_at"`
}

const specMappingSelectSQL = `
	SELECT m.id, m.account_id, COALESCE(a.nickname, ''), m.platform_item_id,
	       COALESCE((
	           SELECT pi.title FROM platform_items pi
	           WHERE pi.item_id = m.platform_item_id AND m.platform_item_id != ''
	           ORDER BY CASE WHEN pi.account_id = m.account_id THEN 0 ELSE 1 END, pi.id DESC
	           LIMIT 1
	       ), ''),
	       m.spec_keyword, m.product_id, COALESCE(p.name, ''), COALESCE(p.sku_code, ''),
	       m.priority, m.enabled, m.created_at
	FROM product_spec_mappings m
	LEFT JOIN accounts a ON a.id = m.account_id
	LEFT JOIN products p ON p.id = m.product_id
`

func scanSpecMappingDTO(sc rowScanner) (specMappingDTO, error) {
	var (
		d          specMappingDTO
		enabledInt int
	)
	err := sc.Scan(
		&d.ID, &d.AccountID, &d.AccountNickname, &d.PlatformItemID, &d.ItemTitle,
		&d.SpecKeyword, &d.ProductID, &d.ProductName, &d.SKUCode,
		&d.Priority, &enabledInt, &d.CreatedAt,
	)
	d.Enabled = enabledInt != 0
	return d, err
}

func (s *Server) handleListSpecMappings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	prodID := parseQueryInt64Ptr(r, "product_id")
	enabled := parseQueryBoolPtr(r, "enabled")
	itemID := strings.TrimSpace(r.URL.Query().Get("platform_item_id"))
	if itemID == "" {
		itemID = strings.TrimSpace(r.URL.Query().Get("item_id"))
	}

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "m.account_id = ?")
		args = append(args, *accID)
	}
	if prodID != nil {
		conds = append(conds, "m.product_id = ?")
		args = append(args, *prodID)
	}
	if itemID != "" {
		conds = append(conds, "m.platform_item_id = ?")
		args = append(args, itemID)
	}
	if enabled != nil {
		conds = append(conds, "m.enabled = ?")
		args = append(args, boolToInt(*enabled))
	}

	rows, err := s.Store.Reader().QueryContext(ctx, specMappingSelectSQL+`
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY m.priority DESC, LENGTH(TRIM(m.spec_keyword)) DESC, m.id DESC
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	out := []specMappingDTO{}
	for rows.Next() {
		if d, scanErr := scanSpecMappingDTO(rows); scanErr == nil {
			out = append(out, d)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateSpecMapping(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID      *int64 `json:"account_id"`
		PlatformItemID string `json:"platform_item_id"`
		ItemID         string `json:"item_id"`
		SpecKeyword    string `json:"spec_keyword"`
		ProductID      int64  `json:"product_id"`
		Priority       int    `json:"priority"`
		Enabled        *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	kw := strings.TrimSpace(body.SpecKeyword)
	if kw == "" {
		writeError(w, http.StatusBadRequest, "spec_keyword 不能为空")
		return
	}
	if body.ProductID <= 0 {
		writeError(w, http.StatusBadRequest, "product_id 必填")
		return
	}

	ctx := r.Context()
	var exists int
	if err := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM products WHERE id = ?`, body.ProductID).Scan(&exists); err != nil {
		writeError(w, http.StatusNotFound, "目标发货商品不存在")
		return
	}

	var accID int64
	if body.AccountID != nil && *body.AccountID > 0 {
		accID = *body.AccountID
	}
	platformItemID := strings.TrimSpace(body.PlatformItemID)
	if platformItemID == "" {
		platformItemID = strings.TrimSpace(body.ItemID)
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, err := s.Store.DB.ExecContext(ctx, `
		INSERT INTO product_spec_mappings (account_id, platform_item_id, spec_keyword, product_id, priority, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, accID, platformItemID, kw, body.ProductID, body.Priority, boolToInt(enabled), nowStr)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, _ := res.LastInsertId()
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "spec_mapping.create",
		fmt.Sprintf("创建规格映射 #%d (%s -> 商品 #%d)", id, kw, body.ProductID))

	d, err := scanSpecMappingDTO(s.Store.DB.QueryRowContext(ctx, specMappingSelectSQL+` WHERE m.id = ?`, id))
	if err != nil {
		writeJSON(w, http.StatusOK, specMappingDTO{
			ID:             id,
			AccountID:      accID,
			PlatformItemID: platformItemID,
			SpecKeyword:    kw,
			ProductID:      body.ProductID,
			Priority:       body.Priority,
			Enabled:        enabled,
			CreatedAt:      nowStr,
		})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleUpdateSpecMapping(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的规格映射 ID")
		return
	}
	var body struct {
		AccountID      *int64  `json:"account_id"`
		PlatformItemID *string `json:"platform_item_id"`
		ItemID         *string `json:"item_id"`
		SpecKeyword    *string `json:"spec_keyword"`
		ProductID      *int64  `json:"product_id"`
		Priority       *int    `json:"priority"`
		Enabled        *bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	cur, err := scanSpecMappingDTO(s.Store.Reader().QueryRowContext(ctx, specMappingSelectSQL+` WHERE m.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "规格映射规则不存在")
		return
	}
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	accID := cur.AccountID
	if body.AccountID != nil {
		if *body.AccountID > 0 {
			accID = *body.AccountID
		} else {
			accID = 0
		}
	}
	platformItemID := cur.PlatformItemID
	if body.PlatformItemID != nil {
		platformItemID = strings.TrimSpace(*body.PlatformItemID)
	} else if body.ItemID != nil {
		platformItemID = strings.TrimSpace(*body.ItemID)
	}
	kw := cur.SpecKeyword
	if body.SpecKeyword != nil {
		kw = strings.TrimSpace(*body.SpecKeyword)
	}
	if kw == "" {
		writeError(w, http.StatusBadRequest, "spec_keyword 不能为空")
		return
	}
	prodID := cur.ProductID
	if body.ProductID != nil {
		prodID = *body.ProductID
	}
	if prodID <= 0 {
		writeError(w, http.StatusBadRequest, "product_id 必填")
		return
	}
	if prodID != cur.ProductID {
		var exists int
		if err := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM products WHERE id = ?`, prodID).Scan(&exists); err != nil {
			writeError(w, http.StatusNotFound, "目标发货商品不存在")
			return
		}
	}
	priority := cur.Priority
	if body.Priority != nil {
		priority = *body.Priority
	}
	enabled := cur.Enabled
	if body.Enabled != nil {
		enabled = *body.Enabled
	}

	if _, err := s.Store.DB.ExecContext(ctx, `
		UPDATE product_spec_mappings
		SET account_id = ?, platform_item_id = ?, spec_keyword = ?, product_id = ?, priority = ?, enabled = ?
		WHERE id = ?
	`, accID, platformItemID, kw, prodID, priority, boolToInt(enabled), id); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "spec_mapping.update",
		fmt.Sprintf("更新规格映射 #%d (%s -> 商品 #%d)", id, kw, prodID))

	updated, err := scanSpecMappingDTO(s.Store.DB.QueryRowContext(ctx, specMappingSelectSQL+` WHERE m.id = ?`, id))
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteSpecMapping(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的规格映射 ID")
		return
	}
	ctx := r.Context()
	res, err := s.Store.DB.ExecContext(ctx, `DELETE FROM product_spec_mappings WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "规格映射规则不存在")
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "spec_mapping.delete", fmt.Sprintf("删除规格映射 #%d", id))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
