package api

import (
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/db"
)

func clientIPFromRequest(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) handlePublicRedeem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code    string `json:"code"`
		Contact string `json:"contact"`
		Email   string `json:"email"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	res, err := s.RedeemSvc.Redeem(r.Context(), body.Code, clientIPFromRequest(r))
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, channels.ErrRateLimited):
			status = http.StatusTooManyRequests
		case errors.Is(err, channels.ErrCodeNotFound):
			status = http.StatusNotFound
		case errors.Is(err, channels.ErrCodeRevoked), errors.Is(err, channels.ErrCodeExpired), errors.Is(err, channels.ErrCodeUsedClosed):
			status = http.StatusGone
		}
		writeJSON(w, status, map[string]any{
			"ok":     false,
			"code":   strings.ToUpper(strings.TrimSpace(body.Code)),
			"status": "error",
			"detail": err.Error(),
			"error":  err.Error(),
		})
		return
	}

	var prodName, warrantyType string
	if pErr := s.Store.Reader().QueryRowContext(r.Context(), `SELECT name, warranty_type FROM products WHERE id = ?`, res.ProductID).Scan(&prodName, &warrantyType); pErr != nil && !errors.Is(pErr, sql.ErrNoRows) {
		slog.Warn("query product warranty notice for public redeem failed", "product_id", res.ProductID, "err", pErr)
	}

	warrantyNotice := "虚拟数字商品一经核销交付即视为已使用，请妥善保存凭证。"
	if warrantyType == "first_login" {
		warrantyNotice = "本商品仅保首登，请尽快验证使用；24 小时内凭原兑换码可重复查看。"
	} else if warrantyType == "full_period" {
		warrantyNotice = "本商品提供周期质保，如有非人为异常请联系客服处理。"
	}

	msg := "兑换成功，凭证已发放"
	if res.Reused {
		msg = "24 小时内重复查询，已返回原发放凭证"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"code":              res.Code,
		"status":            "redeemed",
		"product_name":      prodName,
		"delivered_content": res.DeliveredContent,
		"redeemed_at":       db.FormatUTCTime(res.RedeemedAt),
		"reused":            res.Reused,
		"order_id":          res.OrderID,
		"warranty_notice":   warrantyNotice,
		"message":           msg,
	})
}

func (s *Server) handleSellAuthWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取请求体失败")
		return
	}
	channelCode := strings.TrimSpace(r.URL.Query().Get("channel"))
	res, err := channels.HandleSellAuthWebhook(r.Context(), s.Store, s.FulfillSvc, channelCode, r.Header, rawBody)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "签名") {
			status = http.StatusUnauthorized
		}
		writeError(w, status, err.Error())
		return
	}
	// SellAuth Dynamic Delivery accepts plain text or JSON; return plain text if requested, else JSON with content
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(res.DeliveredContent))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDigisellerWebhook(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uniqueCode := strings.TrimSpace(q.Get("uniquecode"))
	idD := strings.TrimSpace(q.Get("id_d"))
	inv := strings.TrimSpace(q.Get("inv"))
	channelCode := strings.TrimSpace(q.Get("channel"))

	if uniqueCode == "" && r.Method == http.MethodPost {
		var body struct {
			UniqueCode string `json:"uniquecode"`
			Code       string `json:"unique_code"`
			IDD        string `json:"id_d"`
			Inv        string `json:"inv"`
			Channel    string `json:"channel"`
		}
		if decodeJSON(r, &body) == nil {
			uniqueCode = strings.TrimSpace(body.UniqueCode)
			if uniqueCode == "" {
				uniqueCode = strings.TrimSpace(body.Code)
			}
			if idD == "" {
				idD = strings.TrimSpace(body.IDD)
			}
			if inv == "" {
				inv = strings.TrimSpace(body.Inv)
			}
			if channelCode == "" {
				channelCode = strings.TrimSpace(body.Channel)
			}
		}
	}

	res, err := channels.HandleDigisellerRedeem(r.Context(), s.Store, s.FulfillSvc, s.DigisellerCli, channelCode, uniqueCode, idD, inv)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleInboundWebhook(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSpace(chi.URLParam(r, "code"))
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取请求体失败")
		return
	}
	res, err := channels.HandleInboundWebhook(r.Context(), s.Store, s.FulfillSvc, code, r.Header, rawBody)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "鉴权") {
			status = http.StatusUnauthorized
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
