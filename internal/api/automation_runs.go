package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
)

func (s *Server) handleListAutomationRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var accID int64
	if raw := strings.TrimSpace(q.Get("account_id")); raw != "" && raw != "all" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			accID = n
		}
	}
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	runs, summary, err := s.Store.ListAutomationRuns(r.Context(), db.AutomationRunFilter{
		TaskType:  q.Get("task_type"),
		Status:    q.Get("status"),
		AccountID: accID,
		Query:     q.Get("q"),
		Limit:     limit,
	})
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":    runs,
		"summary": summary,
	})
}
