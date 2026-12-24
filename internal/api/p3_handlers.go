package api

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func (s *Server) handleTestAccountProxy(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		ProxyURL string `json:"proxy_url"`
	}
	_ = decodeJSON(r, &body)
	targetProxy := strings.TrimSpace(body.ProxyURL)
	if targetProxy == "" {
		var rawProxy string
		_ = s.Store.Reader().QueryRowContext(r.Context(), `SELECT COALESCE(proxy_url, '') FROM accounts WHERE id = ?`, id).Scan(&rawProxy)
		if strings.TrimSpace(rawProxy) != "" {
			plain, decErr := s.Store.OpenSecret(rawProxy)
			if decErr != nil {
				writeError(w, http.StatusBadRequest, "解密账号代理配置失败")
				return
			}
			targetProxy = strings.TrimSpace(plain)
		}
	}
	if targetProxy == "" {
		writeError(w, http.StatusBadRequest, "该账号未配置代理地址")
		return
	}
	statusCode, latencyMs, tErr := xianyu.TestAccountProxy(r.Context(), targetProxy)
	if tErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          false,
			"latency_ms":  latencyMs,
			"status_code": statusCode,
			"message":     tErr.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"latency_ms":  latencyMs,
		"status_code": statusCode,
		"message":     fmt.Sprintf("代理连通正常（HTTP %d，耗时 %dms）", statusCode, latencyMs),
	})
}

func (s *Server) handleAdjustOrderPrice(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		PriceCNY        float64 `json:"price_cny"`
		TransportFeeCNY float64 `json:"transport_fee_cny"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if body.PriceCNY <= 0 {
		writeError(w, http.StatusBadRequest, "新价格必须大于 0")
		return
	}

	ctx := r.Context()
	var (
		accID     int64
		orderNo   string
		status    string
		oldAmount float64
		itemTitle string
	)
	err = s.Store.Reader().QueryRowContext(ctx, `
		SELECT account_id, order_no, status, COALESCE(amount, 0), COALESCE(item_title, '')
		FROM orders WHERE id = ?
	`, id).Scan(&accID, &orderNo, &status, &oldAmount, &itemTitle)
	if err != nil {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if xianyu.ClassifyOrderStatusBucket(status) != "pending_pay" {
		writeError(w, http.StatusConflict, "仅「待付款」订单支持改价")
		return
	}
	cookie, err := s.getAccountCookie(ctx, accID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	start := time.Now()
	res := xianyu.AdjustOrderPrice(ctx, cookie, orderNo, body.PriceCNY, body.TransportFeeCNY, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		RiskGuard:      s.RiskGuard,
		AccountDBID:    accID,
		IsWrite:        true,
	})
	durMs := time.Since(start).Milliseconds()
	if res == nil || !res.Success {
		msg := "订单改价失败"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:    "unpaid_reprice",
			AccountID:   accID,
			TargetID:    orderNo,
			TargetTitle: itemTitle,
			Status:      "failed",
			Message:     "手动改价：" + msg,
			DurationMs:  durMs,
		})
		writeError(w, http.StatusBadGateway, msg)
		return
	}

	newPrice := math.Round(body.PriceCNY*100) / 100
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET amount = ?, updated_at = ? WHERE id = ?`, newPrice, nowStr, id)
	_ = s.Store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:    id,
		OrderNo:    orderNo,
		EventType:  "PRICE_ADJUSTED",
		Stage:      "pre_pay",
		Actor:      actorFromRequest(r),
		Status:     "ok",
		DurationMs: durMs,
		Summary:    fmt.Sprintf("手动改价：¥%.2f → ¥%.2f", oldAmount, newPrice),
	})
	_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
		TaskType:    "unpaid_reprice",
		AccountID:   accID,
		TargetID:    orderNo,
		TargetTitle: itemTitle,
		Status:      "success",
		Message:     fmt.Sprintf("手动改价：¥%.2f → ¥%.2f", oldAmount, newPrice),
		DurationMs:  durMs,
	})
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "amount": newPrice, "message": res.Message})
}

func (s *Server) handleOrderRequireFlower(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	ctx := r.Context()
	var (
		accID     int64
		orderNo   string
		status    string
		itemTitle string
	)
	err = s.Store.Reader().QueryRowContext(ctx, `
		SELECT account_id, order_no, status, COALESCE(item_title, '')
		FROM orders WHERE id = ?
	`, id).Scan(&accID, &orderNo, &status, &itemTitle)
	if err != nil {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if xianyu.ClassifyOrderStatusBucket(status) != "completed" {
		writeError(w, http.StatusConflict, "仅「已完成」订单支持求小红花")
		return
	}
	cookie, err := s.getAccountCookie(ctx, accID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	start := time.Now()
	res := xianyu.RequireRedFlower(ctx, cookie, orderNo, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		RiskGuard:      s.RiskGuard,
		AccountDBID:    accID,
		IsWrite:        true,
	})
	durMs := time.Since(start).Milliseconds()
	if res == nil || !res.Success {
		msg := "求小红花失败"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:    "flower",
			AccountID:   accID,
			TargetID:    orderNo,
			TargetTitle: itemTitle,
			Status:      "failed",
			Message:     "手动求花：" + msg,
			DurationMs:  durMs,
		})
		writeError(w, http.StatusBadGateway, msg)
		return
	}
	_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
		RunKey:      fmt.Sprintf("flower:%d:%s", accID, orderNo),
		TaskType:    "flower",
		AccountID:   accID,
		TargetID:    orderNo,
		TargetTitle: itemTitle,
		Status:      "success",
		Message:     "手动发送求小红花卡片成功",
		DurationMs:  durMs,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": res.Message})
}

func (s *Server) handleGetExtAgentConfig(w http.ResponseWriter, r *http.Request) {
	cfg := xianyu.LoadExtAgentConfig(r.Context(), s.Store)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":          cfg.Enabled,
		"protocol":         cfg.Protocol,
		"base_url":         cfg.BaseURL,
		"has_api_key":      cfg.APIKey != "",
		"timeout_sec":      cfg.TimeoutSec,
		"pass_order_stage": cfg.PassOrderStage,
	})
}

func (s *Server) handlePutExtAgentConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled        *bool   `json:"enabled"`
		Protocol       *string `json:"protocol"`
		BaseURL        *string `json:"base_url"`
		APIKey         *string `json:"api_key"`
		TimeoutSec     *int    `json:"timeout_sec"`
		PassOrderStage *bool   `json:"pass_order_stage"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ctx := r.Context()
	if body.Enabled != nil {
		_ = s.Store.SetSetting(ctx, "ext_agent_enabled", strconv.FormatBool(*body.Enabled))
	}
	if body.Protocol != nil {
		p := strings.ToLower(strings.TrimSpace(*body.Protocol))
		if p != xianyu.ExtAgentProtocolWebhookV1 && p != xianyu.ExtAgentProtocolDify && p != xianyu.ExtAgentProtocolFastGPT {
			writeError(w, http.StatusBadRequest, "protocol 仅支持 webhook_v1 / dify / fastgpt")
			return
		}
		_ = s.Store.SetSetting(ctx, "ext_agent_protocol", p)
	}
	if body.BaseURL != nil {
		_ = s.Store.SetSetting(ctx, "ext_agent_base_url", strings.TrimSpace(*body.BaseURL))
	}
	if body.APIKey != nil {
		trimmed := strings.TrimSpace(*body.APIKey)
		if trimmed == "" {
			_ = s.Store.SetSetting(ctx, "ext_agent_api_key", "")
		} else {
			sealed, err := s.Store.SealSecret(trimmed)
			if err != nil {
				writeInternalError(w, r, "api", err)
				return
			}
			_ = s.Store.SetSetting(ctx, "ext_agent_api_key", sealed)
		}
	}
	if body.TimeoutSec != nil {
		n := *body.TimeoutSec
		if n < 3 {
			n = 3
		} else if n > 60 {
			n = 60
		}
		_ = s.Store.SetSetting(ctx, "ext_agent_timeout_sec", strconv.Itoa(n))
	}
	if body.PassOrderStage != nil {
		_ = s.Store.SetSetting(ctx, "ext_agent_pass_order_stage", strconv.FormatBool(*body.PassOrderStage))
	}
	s.handleGetExtAgentConfig(w, r)
}

func (s *Server) handleTestExtAgent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Protocol string `json:"protocol"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
		Text     string `json:"text"`
	}
	_ = decodeJSON(r, &body)
	cfg := xianyu.LoadExtAgentConfig(r.Context(), s.Store)
	if strings.TrimSpace(body.Protocol) != "" {
		cfg.Protocol = strings.TrimSpace(body.Protocol)
	}
	if strings.TrimSpace(body.BaseURL) != "" {
		cfg.BaseURL = strings.TrimSpace(body.BaseURL)
	}
	if strings.TrimSpace(body.APIKey) != "" {
		cfg.APIKey = strings.TrimSpace(body.APIKey)
	}
	testText := strings.TrimSpace(body.Text)
	if testText == "" {
		testText = "你好，请问还在吗？"
	}
	start := time.Now()
	res, err := xianyu.CallExternalAgent(r.Context(), cfg, xianyu.ExtAgentRequest{
		AccountDBID:    0,
		ConversationID: "xyhub-connectivity-test",
		ItemTitle:      "测试商品",
		ItemPriceCNY:   19.9,
		Text:           testText,
	})
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          false,
			"duration_ms": durMs,
			"message":     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"handled":     res.Handled,
		"reply_text":  res.ReplyText,
		"duration_ms": durMs,
		"message":     fmt.Sprintf("连接成功（耗时 %dms）", durMs),
	})
}

func (s *Server) handleUpdateConversationNote(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureP3Migrations(r.Context(), s.Store.DB)
	idStr := strings.TrimSpace(chi.URLParam(r, "id"))
	var body struct {
		BuyerNote string `json:"buyer_note"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	note := strings.TrimSpace(body.BuyerNote)
	if runes := []rune(note); len(runes) > 500 {
		note = string(runes[:500])
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	var resErr error
	if n, err := strconv.ParseInt(idStr, 10, 64); err == nil && n > 0 {
		_, resErr = s.Store.DB.ExecContext(r.Context(), `
			UPDATE chat_conversations SET buyer_note = ?, updated_at = ? WHERE id = ? OR conversation_id = ?
		`, note, nowStr, n, idStr)
	} else {
		_, resErr = s.Store.DB.ExecContext(r.Context(), `
			UPDATE chat_conversations SET buyer_note = ?, updated_at = ? WHERE conversation_id = ?
		`, note, nowStr, idStr)
	}
	if resErr != nil {
		writeInternalError(w, r, "api", resErr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "buyer_note": note})
}

type chatQuickReplyItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

func (s *Server) handleGetQuickReplies(w http.ResponseWriter, r *http.Request) {
	raw, found, _ := s.Store.GetSetting(r.Context(), "chat_quick_replies_json", "")
	items := []chatQuickReplyItem{}
	if found && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &items)
	}
	if items == nil {
		items = []chatQuickReplyItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handlePutQuickReplies(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []chatQuickReplyItem `json:"items"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	clean := make([]chatQuickReplyItem, 0, len(body.Items))
	for i, it := range body.Items {
		content := strings.TrimSpace(it.Content)
		if content == "" {
			continue
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			runes := []rune(content)
			if len(runes) > 12 {
				title = string(runes[:12])
			} else {
				title = content
			}
		}
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("qr-%d-%d", time.Now().UnixMilli(), i)
		}
		clean = append(clean, chatQuickReplyItem{ID: id, Title: title, Content: content})
		if len(clean) >= 50 {
			break
		}
	}
	b, _ := json.Marshal(clean)
	if err := s.Store.SetSetting(r.Context(), "chat_quick_replies_json", string(b)); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": clean})
}

func (s *Server) handleBulkImportListings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CSVText      string `json:"csv_text"`
		AccountID    *int64 `json:"account_id"`
		SaveAsPreset bool   `json:"save_as_preset"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	rawText := strings.TrimSpace(strings.TrimPrefix(body.CSVText, "\uFEFF"))
	if rawText == "" {
		writeError(w, http.StatusBadRequest, "导入内容不能为空")
		return
	}
	firstLine := rawText
	if idx := strings.IndexByte(rawText, '\n'); idx >= 0 {
		firstLine = rawText[:idx]
	}
	reader := csv.NewReader(bytes.NewBufferString(rawText))
	if strings.Count(firstLine, "\t") > strings.Count(firstLine, ",") {
		reader.Comma = '\t'
	}
	reader.FieldsPerRecord = -1

	var records [][]string
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "CSV/TSV 解析失败："+err.Error())
			return
		}
		records = append(records, rec)
		if len(records) > 201 {
			writeError(w, http.StatusBadRequest, "单次最多导入 200 行商品")
			return
		}
	}
	if len(records) < 2 {
		writeError(w, http.StatusBadRequest, "至少需要表头和 1 行数据")
		return
	}

	colIdx := map[string]int{}
	for i, h := range records[0] {
		key := strings.ToLower(strings.TrimSpace(h))
		colIdx[key] = i
	}
	getCell := func(row []string, names ...string) string {
		for _, n := range names {
			if idx, ok := colIdx[n]; ok && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
		}
		return ""
	}

	ctx := r.Context()
	type rowResult struct {
		Row               int    `json:"row"`
		OK                bool   `json:"ok"`
		Title             string `json:"title,omitempty"`
		ListingID         int64  `json:"listing_id,omitempty"`
		ComplianceVerdict string `json:"compliance_verdict,omitempty"`
		Error             string `json:"error,omitempty"`
	}
	results := make([]rowResult, 0, len(records)-1)
	created := 0
	blocked := 0
	nowStr := db.FormatUTCTime(db.NowUTC())
	isPreset := 0
	if body.SaveAsPreset {
		isPreset = 1
	}

	for rowNum, rec := range records[1:] {
		title := getCell(rec, "title", "标题")
		desc := getCell(rec, "description", "desc", "描述")
		priceStr := getCell(rec, "price_cny", "price", "价格")
		qtyStr := getCell(rec, "quantity", "qty", "库存")
		catName := getCell(rec, "category_name", "category", "类目")
		imgsRaw := getCell(rec, "image_urls", "images", "图片")
		if title == "" {
			results = append(results, rowResult{Row: rowNum + 2, OK: false, Error: "标题为空"})
			continue
		}
		price, pErr := strconv.ParseFloat(priceStr, 64)
		if pErr != nil || price <= 0 {
			results = append(results, rowResult{Row: rowNum + 2, OK: false, Title: title, Error: "价格无效"})
			continue
		}
		qty := 1
		if qtyStr != "" {
			if n, qErr := strconv.Atoi(qtyStr); qErr == nil && n > 0 {
				qty = n
			}
		}
		if desc == "" {
			desc = title
		}

		scanRes, sErr := compliance.ScanContentWithStore(ctx, s.Store, title, desc)
		if sErr != nil {
			scanRes = compliance.ScanContent(title, desc)
		}
		if !scanRes.Passed || scanRes.Verdict == compliance.VerdictBlock {
			blocked++
			results = append(results, rowResult{
				Row:               rowNum + 2,
				OK:                false,
				Title:             title,
				ComplianceVerdict: scanRes.Verdict,
				Error:             "未通过违禁词合规检测，已拦截",
			})
			continue
		}

		var imgs []string
		for _, part := range strings.Split(imgsRaw, "|") {
			if u := strings.TrimSpace(part); u != "" {
				imgs = append(imgs, u)
			}
		}
		if imgs == nil {
			imgs = []string{}
		}
		imgsJSON, _ := json.Marshal(imgs)

		var accID int64
		if body.AccountID != nil && *body.AccountID > 0 {
			accID = *body.AccountID
		} else {
			_ = s.Store.Reader().QueryRowContext(ctx, `SELECT id FROM accounts ORDER BY enabled DESC, id ASC LIMIT 1`).Scan(&accID)
		}
		if accID <= 0 {
			results = append(results, rowResult{Row: rowNum + 2, OK: false, Title: title, Error: "请先添加至少一个闲鱼账号"})
			continue
		}
		insRes, insErr := s.Store.DB.ExecContext(ctx, `
			INSERT INTO listings (
				account_id, title, description, price, quantity, category_name,
				image_paths, is_preset, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'draft', ?, ?)
		`, accID, title, desc, price, qty, catName, string(imgsJSON), isPreset, nowStr, nowStr)
		if insErr != nil {
			results = append(results, rowResult{Row: rowNum + 2, OK: false, Title: title, Error: insErr.Error()})
			continue
		}
		lid, _ := insRes.LastInsertId()
		created++
		results = append(results, rowResult{
			Row:               rowNum + 2,
			OK:                true,
			Title:             title,
			ListingID:         lid,
			ComplianceVerdict: scanRes.Verdict,
		})
	}

	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"created": created,
		"blocked": blocked,
		"total":   len(results),
		"results": results,
		"message": fmt.Sprintf("批量导入完成：成功创建 %d 条，合规拦截 %d 条", created, blocked),
	})
}
