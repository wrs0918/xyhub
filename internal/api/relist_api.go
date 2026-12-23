package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/xianyu"
)

func (s *Server) handleExposureRelistPreview(w http.ResponseWriter, r *http.Request) {
	var req xianyu.ZombieRelistPreviewReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	req.ItemID = strings.TrimSpace(req.ItemID)
	if req.ItemID == "" {
		writeError(w, http.StatusBadRequest, "item_id 不能为空")
		return
	}

	ctx := r.Context()
	eff, err := s.loadEffectiveSettings(ctx)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	aiCfg := xianyu.AIConfig{
		BaseURL:  xianyu.NormalizeAIBaseURL(strings.TrimSpace(eff.AIBaseURL)),
		APIKey:   strings.TrimSpace(eff.AIAPIKey),
		Model:    strings.TrimSpace(eff.AIModel),
		ProxyURL: strings.TrimSpace(eff.AIProxyURL),
	}

	var mtopOpts *xianyu.MTOPOptions
	var accID int64
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? LIMIT 1`, req.ItemID).Scan(&accID); qErr == nil && accID > 0 {
		mtopOpts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		}
	}

	preview, err := xianyu.PreviewZombieRelist(ctx, s.Store, aiCfg, req, mtopOpts)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(err.Error(), "不存在") || strings.Contains(lower, "not found") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleExposureRelistExecute(w http.ResponseWriter, r *http.Request) {
	var req xianyu.ZombieRelistExecuteReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	req.ItemID = strings.TrimSpace(req.ItemID)
	if req.ItemID == "" {
		writeError(w, http.StatusBadRequest, "item_id 不能为空")
		return
	}
	if s.Cfg != nil {
		req.StaticRoot = s.Cfg.DataDir
	}

	ctx := r.Context()
	req.AIConfig = xianyu.LoadAICSConfig(ctx, s.Store, s.fallbackAIConfig()).ToAIConfig()
	if s.ImageOCRHTTPClient != nil {
		req.AIConfig.HTTPClient = s.ImageOCRHTTPClient
	}
	var mtopOpts *xianyu.MTOPOptions
	var accID int64
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT account_id FROM platform_items WHERE item_id = ? LIMIT 1`, req.ItemID).Scan(&accID); qErr == nil && accID > 0 {
		mtopOpts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		}
	}

	res, err := xianyu.ExecuteZombieRelist(ctx, s.Store, s.RiskGuard, req, mtopOpts)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(err.Error(), "不存在") || strings.Contains(lower, "not found") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "exposure.relist", fmt.Sprintf("僵尸商品洗白重发 %s (%s): %s", req.ItemID, res.Mode, res.Message))
	s.EmitEvent("exposure.relisted", map[string]any{
		"old_item_id":      res.OldItemID,
		"new_item_id":      res.NewItemID,
		"listing_id":       res.ListingID,
		"mode":             res.Mode,
		"old_unshelved":    res.OldUnshelved,
		"images_refreshed": res.ImagesRefreshed,
		"success":          res.Success,
	})

	writeJSON(w, http.StatusOK, res)
}
