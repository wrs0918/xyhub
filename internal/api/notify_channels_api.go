package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/notify"
)

func (s *Server) handleListNotificationChannels(w http.ResponseWriter, r *http.Request) {
	if s.NotifySvc == nil {
		writeError(w, http.StatusInternalServerError, "通知服务未初始化")
		return
	}
	snap := s.NotifySvc.GetChannelsSnapshot(r.Context())
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleUpdateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.NotifySvc == nil {
		writeError(w, http.StatusInternalServerError, "通知服务未初始化")
		return
	}
	channelID := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, ok := notify.LookupChannelSpec(channelID); !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("未知通知渠道: %s", channelID))
		return
	}

	var body struct {
		Enabled     *bool          `json:"enabled"`
		Config      map[string]any `json:"config"`
		ClearSecret bool           `json:"clear_secret"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	view, snap, err := s.NotifySvc.UpdateChannel(r.Context(), channelID, body.Enabled, body.Config, body.ClearSecret)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.Store.InvalidateSettingsCache()
	s.invalidateReadCache()
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "notify.channel.update", fmt.Sprintf("更新通知渠道 %s (enabled=%v)", channelID, view.Enabled))
	writeJSON(w, http.StatusOK, map[string]any{
		"channel":         view,
		"active_count":    snap.ActiveCount,
		"active_channels": snap.ActiveChannels,
		"active_labels":   snap.ActiveLabels,
	})
}

func (s *Server) handleTestNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.NotifySvc == nil {
		writeError(w, http.StatusInternalServerError, "通知服务未初始化")
		return
	}
	channelID := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, ok := notify.LookupChannelSpec(channelID); !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("未知通知渠道: %s", channelID))
		return
	}

	var body struct {
		Config  map[string]any `json:"config"`
		Message string         `json:"message"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ok, detail, latencyMs := s.NotifySvc.TestSingleChannel(r.Context(), channelID, body.Config, body.Message)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         ok,
		"channel":    channelID,
		"detail":     detail,
		"latency_ms": latencyMs,
	})
}
