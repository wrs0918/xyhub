package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

type channelDTO struct {
	ID             int64          `json:"id"`
	Code           string         `json:"code"`
	Name           string         `json:"name"`
	Kind           string         `json:"kind"`
	Enabled        bool           `json:"enabled"`
	HasSecret      bool           `json:"has_secret"`
	HasAPIKey      bool           `json:"has_api_key"`
	Config         map[string]any `json:"config"`
	FeeRate        float64        `json:"fee_rate"`
	FeeCapCNY      *float64       `json:"fee_cap_cny"`
	WebhookURL     string         `json:"webhook_url"`
	LastSyncAt     *string        `json:"last_sync_at"`
	LastSyncStatus string         `json:"last_sync_status"`
	LastSyncError  string         `json:"last_sync_error"`
	CreatedAt      string         `json:"created_at"`
	UpdatedAt      string         `json:"updated_at"`
}

func validateChannelOutboundURLs(ctx context.Context, cfgMap map[string]any) error {
	if len(cfgMap) == 0 {
		return nil
	}
	checkKey := func(m map[string]any, key string) error {
		raw, ok := m[key]
		if !ok || raw == nil {
			return nil
		}
		s, okStr := raw.(string)
		if !okStr {
			return nil
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil
		}
		if _, err := security.AssertURLAllowed(ctx, trimmed, false); err != nil {
			return fmt.Errorf("%s 地址未通过安全校验: %w", key, err)
		}
		return nil
	}
	for _, k := range []string{"outbound_webhook_url", "outbound_url", "outbound_api_base", "api_base", "base_url"} {
		if err := checkKey(cfgMap, k); err != nil {
			return err
		}
	}
	if ob, ok := cfgMap["outbound"].(map[string]any); ok {
		for _, k := range []string{"url", "outbound_url", "outbound_api_base", "api_base", "base_url"} {
			if err := checkKey(ob, k); err != nil {
				return err
			}
		}
	}
	return nil
}

func channelWebhookURL(kind, code string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "sellauth":
		return "/api/webhooks/sellauth"
	case "digiseller":
		return "/api/webhooks/digiseller"
	default:
		return "/api/webhooks/inbound/" + code
	}
}

func (s *Server) hasChannelSecret(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if s != nil && s.Store != nil {
		if plain, err := s.Store.OpenSecret(trimmed); err == nil {
			return strings.TrimSpace(plain) != ""
		}
	}
	return true
}

func (s *Server) queryChannels(ctx context.Context, singleID *int64) ([]channelDTO, error) {
	if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
		return nil, err
	}
	where := ""
	args := []any{}
	if singleID != nil {
		where = "WHERE id = ?"
		args = append(args, *singleID)
	}
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny,
		       last_sync_at, COALESCE(last_sync_status, ''), COALESCE(last_sync_error, ''),
		       created_at, updated_at
		FROM channel_configs
		`+where+`
		ORDER BY id ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []channelDTO{}
	for rows.Next() {
		var (
			d          channelDTO
			secret     string
			apiKey     string
			cfgJSON    string
			feeCap     sql.NullFloat64
			lastSyncAt sql.NullString
		)
		if err := rows.Scan(
			&d.ID, &d.Code, &d.Name, &d.Kind, &d.Enabled, &secret, &apiKey, &cfgJSON,
			&d.FeeRate, &feeCap, &lastSyncAt, &d.LastSyncStatus, &d.LastSyncError,
			&d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			continue
		}
		d.HasSecret = s.hasChannelSecret(secret)
		d.HasAPIKey = s.hasChannelSecret(apiKey)
		d.Config = security.RedactConfig(suppliers.ParseJSONMap(cfgJSON))
		if feeCap.Valid {
			v := feeCap.Float64
			d.FeeCapCNY = &v
		}
		if lastSyncAt.Valid && strings.TrimSpace(lastSyncAt.String) != "" {
			v := lastSyncAt.String
			d.LastSyncAt = &v
		}
		d.WebhookURL = channelWebhookURL(d.Kind, d.Code)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.queryChannels(r.Context(), nil)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	if err := db.EnsureP2Migrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	var body struct {
		Code      string         `json:"code"`
		Name      string         `json:"name"`
		Kind      string         `json:"kind"`
		Enabled   *bool          `json:"enabled"`
		Secret    string         `json:"secret"`
		APIKey    string         `json:"api_key"`
		Config    map[string]any `json:"config"`
		FeeRate   float64        `json:"fee_rate"`
		FeeCapCNY *float64       `json:"fee_cap_cny"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	code := strings.ToLower(strings.TrimSpace(body.Code))
	if code == "" || strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "code 和 name 不能为空")
		return
	}
	if err := validateChannelOutboundURLs(r.Context(), body.Config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	kind := strings.ToLower(strings.TrimSpace(body.Kind))
	if kind == "" {
		kind = "inbound"
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	cfgJSON, _ := json.Marshal(body.Config)
	if body.Config == nil {
		cfgJSON = []byte("{}")
	}

	rawSecret := strings.TrimSpace(body.Secret)
	if isRedactedPlaceholder(rawSecret) {
		rawSecret = ""
	}
	sealedSecret, err := s.Store.SealSecret(rawSecret)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	rawAPIKey := strings.TrimSpace(body.APIKey)
	if isRedactedPlaceholder(rawAPIKey) {
		rawAPIKey = ""
	}
	sealedAPIKey, err := s.Store.SealSecret(rawAPIKey)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO channel_configs (
			code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, code, strings.TrimSpace(body.Name), kind, boolToInt(enabled), sealedSecret,
		sealedAPIKey, string(cfgJSON), body.FeeRate, body.FeeCapCNY, nowStr, nowStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("创建渠道失败: %v", err))
		return
	}
	id, _ := res.LastInsertId()
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "channel.create", fmt.Sprintf("创建渠道 %s (%s)", code, kind))
	list, _ := s.queryChannels(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handlePatchChannel(w http.ResponseWriter, r *http.Request) {
	if err := db.EnsureP2Migrations(r.Context(), s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的渠道 ID")
		return
	}
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	for _, k := range []string{"code", "name", "kind"} {
		if v, ok := raw[k]; ok && v != nil {
			sets = append(sets, k+" = ?")
			args = append(args, strings.TrimSpace(fmt.Sprint(v)))
		}
	}
	if v, ok := raw["enabled"]; ok {
		if b, ok := v.(bool); ok {
			sets = append(sets, "enabled = ?")
			args = append(args, boolToInt(b))
		}
	}
	if v, ok := raw["secret"]; ok && v != nil {
		trimmed := strings.TrimSpace(fmt.Sprint(v))
		if trimmed != "" && !isRedactedPlaceholder(trimmed) {
			sealedSecret, err := s.Store.SealSecret(trimmed)
			if err != nil {
				writeInternalError(w, r, "api", err)
				return
			}
			sets = append(sets, "secret = ?")
			args = append(args, sealedSecret)
		}
	}
	if v, ok := raw["api_key"]; ok && v != nil {
		trimmed := strings.TrimSpace(fmt.Sprint(v))
		if trimmed != "" && !isRedactedPlaceholder(trimmed) {
			sealedAPIKey, err := s.Store.SealSecret(trimmed)
			if err != nil {
				writeInternalError(w, r, "api", err)
				return
			}
			sets = append(sets, "api_key = ?")
			args = append(args, sealedAPIKey)
		}
	}
	if v, ok := raw["config"]; ok && v != nil {
		newCfg, okMap := v.(map[string]any)
		if !okMap {
			writeError(w, http.StatusBadRequest, "config 必须为 JSON 对象")
			return
		}
		var oldCfgJSON string
		if qErr := s.Store.Reader().QueryRowContext(r.Context(), `SELECT COALESCE(config_json, '{}') FROM channel_configs WHERE id = ?`, id).Scan(&oldCfgJSON); qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "渠道不存在")
				return
			}
			writeInternalError(w, r, "api", qErr)
			return
		}
		mergedCfg := security.MergeConfig(suppliers.ParseJSONMap(oldCfgJSON), newCfg)
		if err := validateChannelOutboundURLs(r.Context(), mergedCfg); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		b, mErr := json.Marshal(mergedCfg)
		if mErr != nil {
			writeError(w, http.StatusBadRequest, "config 序列化失败")
			return
		}
		sets = append(sets, "config_json = ?")
		args = append(args, string(b))
	}
	if v, ok := raw["fee_rate"]; ok && v != nil {
		if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "fee_rate = ?")
			args = append(args, f)
		}
	}
	if v, ok := raw["fee_cap_cny"]; ok {
		if v == nil {
			sets = append(sets, "fee_cap_cny = NULL")
		} else if f, ok := suppliers.ToFloat(v); ok {
			sets = append(sets, "fee_cap_cny = ?")
			args = append(args, f)
		}
	}
	args = append(args, id)

	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE channel_configs SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "渠道不存在")
		return
	}
	list, _ := s.queryChannels(r.Context(), &id)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的渠道 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `DELETE FROM channel_configs WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "渠道不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSyncChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的渠道 ID")
		return
	}
	var exists int
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM channel_configs WHERE id = ?`, id).Scan(&exists); qErr != nil {
		if errors.Is(qErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "渠道不存在")
			return
		}
		writeInternalError(w, r, "api", qErr)
		return
	}

	var body struct {
		ProductIDs []int64 `json:"product_ids"`
	}
	_ = decodeJSON(r, &body)

	opts := make([]channels.OutboundSyncOptions, 0, len(s.ChannelSyncOpts)+1)
	opts = append(opts, s.ChannelSyncOpts...)
	opts = append(opts, channels.OutboundSyncOptions{ChannelIDs: []int64{id}})

	report, err := channels.SyncProductsToChannels(ctx, s.Store, s.NotifySvc, body.ProductIDs, "manual", opts...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "channel.sync", fmt.Sprintf("手动同步渠道 #%d (synced=%d failed=%d skipped=%d)", id, report.Synced, report.Failed, report.Skipped))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       report.Failed == 0,
		"reason":   report.Reason,
		"channels": report.Channels,
		"synced":   report.Synced,
		"failed":   report.Failed,
		"skipped":  report.Skipped,
	})
}

func (s *Server) handleListChannelSyncLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的渠道 ID")
		return
	}
	var exists int
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM channel_configs WHERE id = ?`, id).Scan(&exists); qErr != nil {
		if errors.Is(qErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "渠道不存在")
			return
		}
		writeInternalError(w, r, "api", qErr)
		return
	}
	limit := parseQueryInt(r, "limit", 50)
	logs, err := channels.ListChannelSyncLogs(ctx, s.Store, id, limit)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

// --------------------------------------------------------------------------- Redeem Codes

type redeemCodeDTO struct {
	ID               int64   `json:"id"`
	Code             string  `json:"code"`
	ProductID        int64   `json:"product_id"`
	ProductName      string  `json:"product_name,omitempty"`
	BatchID          string  `json:"batch_id"`
	Channel          string  `json:"channel"`
	PriceCNY         float64 `json:"price_cny"`
	Status           string  `json:"status"`
	OrderID          *int64  `json:"order_id"`
	DeliveredContent *string `json:"delivered_content"`
	RedeemedAt       *string `json:"redeemed_at"`
	RedeemedIP       *string `json:"redeemed_ip"`
	ExpiresAt        *string `json:"expires_at"`
	CreatedAt        string  `json:"created_at"`
}

func (s *Server) queryRedeemCodes(ctx context.Context, conds []string, args []any, limit int) ([]redeemCodeDTO, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	where := "1=1"
	if len(conds) > 0 {
		where = strings.Join(conds, " AND ")
	}
	args = append(args, limit)
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT r.id, r.code, r.product_id, COALESCE(p.name, ''), r.batch_id, r.channel, r.price_cny,
		       r.status, r.order_id, r.delivered_content, r.redeemed_at, r.redeemed_ip, r.expires_at, r.created_at
		FROM redeem_codes r
		LEFT JOIN products p ON p.id = r.product_id
		WHERE `+where+`
		ORDER BY r.id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []redeemCodeDTO{}
	for rows.Next() {
		var (
			d          redeemCodeDTO
			orderID    sql.NullInt64
			deliv      sql.NullString
			redeemedAt sql.NullString
			redeemedIP sql.NullString
			expiresAt  sql.NullString
		)
		if err := rows.Scan(
			&d.ID, &d.Code, &d.ProductID, &d.ProductName, &d.BatchID, &d.Channel, &d.PriceCNY,
			&d.Status, &orderID, &deliv, &redeemedAt, &redeemedIP, &expiresAt, &d.CreatedAt,
		); err != nil {
			continue
		}
		if orderID.Valid {
			v := orderID.Int64
			d.OrderID = &v
		}
		d.DeliveredContent = nullStrPtr(deliv.String)
		d.RedeemedAt = nullStrPtr(redeemedAt.String)
		d.RedeemedIP = nullStrPtr(redeemedIP.String)
		d.ExpiresAt = nullStrPtr(expiresAt.String)
		out = append(out, d)
	}
	return out, nil
}

func (s *Server) handleListRedeemCodes(w http.ResponseWriter, r *http.Request) {
	conds := []string{}
	args := []any{}
	if pid := parseQueryInt64Ptr(r, "product_id"); pid != nil {
		conds = append(conds, "r.product_id = ?")
		args = append(args, *pid)
	}
	if batch := strings.TrimSpace(r.URL.Query().Get("batch_id")); batch != "" {
		conds = append(conds, "r.batch_id = ?")
		args = append(args, batch)
	}
	if ch := strings.TrimSpace(r.URL.Query().Get("channel")); ch != "" {
		conds = append(conds, "r.channel = ?")
		args = append(args, ch)
	}
	if st := strings.TrimSpace(r.URL.Query().Get("status")); st != "" && st != "all" {
		conds = append(conds, "r.status = ?")
		args = append(args, st)
	}
	limit := parseQueryInt(r, "limit", 200)
	list, err := s.queryRedeemCodes(r.Context(), conds, args, limit)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateRedeemCodes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProductID     int64   `json:"product_id"`
		Count         int     `json:"count"`
		Channel       string  `json:"channel"`
		PriceCNY      float64 `json:"price_cny"`
		ExpiresInDays *int    `json:"expires_in_days"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if body.Count <= 0 {
		body.Count = 1
	}
	var expAt *time.Time
	if body.ExpiresInDays != nil && *body.ExpiresInDays > 0 {
		t := db.NowUTC().Add(time.Duration(*body.ExpiresInDays) * 24 * time.Hour)
		expAt = &t
	}
	batchID, _, err := channels.GenerateRedeemCodes(r.Context(), s.Store, body.ProductID, body.Count, body.PriceCNY, body.Channel, expAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	codes, _ := s.queryRedeemCodes(r.Context(), []string{"r.batch_id = ?"}, []any{batchID}, body.Count)
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "redeem.generate", fmt.Sprintf("生成 %d 个兑换码 (batch=%s, product=%d)", len(codes), batchID, body.ProductID))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"batch_id": batchID,
		"count":    len(codes),
		"codes":    codes,
	})
}

func (s *Server) handleDeleteRedeemCode(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的兑换码 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `UPDATE redeem_codes SET status = 'revoked' WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "兑换码不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
