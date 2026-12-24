package db

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// AutomationRun captures a single execution attempt of an automated background
// or event-driven task (polish, auto_rate, confirm_nudge, zombie_relist,
// growth_experiment, item_removed_probe, image_ocr_gate, unpaid_reprice,
// bargain_freeship, flower, rate_gift, first_reply, agent_reply).
type AutomationRun struct {
	ID          int64  `json:"id"`
	RunKey      string `json:"run_key,omitempty"`
	TaskType    string `json:"task_type"`
	AccountID   int64  `json:"account_id"`
	TargetID    string `json:"target_id"`
	TargetTitle string `json:"target_title"`
	Status      string `json:"status"` // success | failed | skipped | claimed
	Message     string `json:"message"`
	DurationMs  int64  `json:"duration_ms"`
	CreatedAt   string `json:"created_at"`
}

// AutomationRunFilter specifies optional filters for listing automation runs.
type AutomationRunFilter struct {
	TaskType  string
	Status    string
	AccountID int64
	Query     string
	Limit     int
}

var automationRunInsertCounter atomic.Int64

const (
	automationRunMaxRows = 5000
	automationRunMaxAge  = 30 * 24 * time.Hour
)

func sanitizeAutomationRun(r AutomationRun) AutomationRun {
	r.RunKey = strings.TrimSpace(r.RunKey)
	r.TaskType = strings.TrimSpace(r.TaskType)
	if r.TaskType == "" {
		r.TaskType = "unknown"
	}
	r.TargetID = strings.TrimSpace(r.TargetID)
	r.TargetTitle = strings.TrimSpace(r.TargetTitle)
	if len([]rune(r.TargetTitle)) > 160 {
		r.TargetTitle = string([]rune(r.TargetTitle)[:160])
	}
	st := strings.ToLower(strings.TrimSpace(r.Status))
	switch st {
	case "success", "failed", "skipped", "claimed":
		r.Status = st
	default:
		r.Status = "success"
	}
	msg := RedactOrderLogText(strings.TrimSpace(r.Message))
	if len([]rune(msg)) > 600 {
		msg = string([]rune(msg)[:600])
	}
	r.Message = msg
	if r.DurationMs < 0 {
		r.DurationMs = 0
	}
	if strings.TrimSpace(r.CreatedAt) == "" {
		r.CreatedAt = FormatUTCTime(NowUTC())
	}
	return r
}

// RecordAutomationRun persists (or updates on matching non-empty run_key) one
// automation execution record with secret redaction and periodic retention pruning.
func (s *Store) RecordAutomationRun(ctx context.Context, r AutomationRun) error {
	if s == nil || s.DB == nil {
		return nil
	}
	if err := EnsureP3Migrations(ctx, s.DB); err != nil {
		return err
	}
	r = sanitizeAutomationRun(r)
	if r.RunKey != "" {
		_, err := s.DB.ExecContext(ctx, `
			INSERT INTO automation_runs (run_key, task_type, account_id, target_id, target_title, status, message, duration_ms, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(run_key) WHERE run_key != '' DO UPDATE SET
				task_type = excluded.task_type,
				account_id = excluded.account_id,
				target_id = CASE WHEN excluded.target_id != '' THEN excluded.target_id ELSE automation_runs.target_id END,
				target_title = CASE WHEN excluded.target_title != '' THEN excluded.target_title ELSE automation_runs.target_title END,
				status = excluded.status,
				message = excluded.message,
				duration_ms = excluded.duration_ms,
				created_at = excluded.created_at
		`, r.RunKey, r.TaskType, r.AccountID, r.TargetID, r.TargetTitle, r.Status, r.Message, r.DurationMs, r.CreatedAt)
		if err != nil {
			return err
		}
	} else {
		_, err := s.DB.ExecContext(ctx, `
			INSERT INTO automation_runs (run_key, task_type, account_id, target_id, target_title, status, message, duration_ms, created_at)
			VALUES ('', ?, ?, ?, ?, ?, ?, ?, ?)
		`, r.TaskType, r.AccountID, r.TargetID, r.TargetTitle, r.Status, r.Message, r.DurationMs, r.CreatedAt)
		if err != nil {
			return err
		}
	}

	if automationRunInsertCounter.Add(1)%100 == 0 {
		s.pruneAutomationRuns(ctx)
	}
	return nil
}

// ClaimAutomationRun atomically inserts a row keyed by r.RunKey using INSERT OR IGNORE.
// Returns true ONLY for the single caller that successfully claimed the key.
func (s *Store) ClaimAutomationRun(ctx context.Context, r AutomationRun) (bool, error) {
	if s == nil || s.DB == nil {
		return false, fmt.Errorf("database store is nil")
	}
	if err := EnsureP3Migrations(ctx, s.DB); err != nil {
		return false, err
	}
	r = sanitizeAutomationRun(r)
	if r.RunKey == "" {
		return false, fmt.Errorf("run_key is required for ClaimAutomationRun")
	}
	if r.Status == "" || r.Status == "success" {
		r.Status = "claimed"
	}
	res, err := s.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO automation_runs (run_key, task_type, account_id, target_id, target_title, status, message, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.RunKey, r.TaskType, r.AccountID, r.TargetID, r.TargetTitle, r.Status, r.Message, r.DurationMs, r.CreatedAt)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// ReleaseAutomationRunClaim removes a previously claimed run_key so a transient
// auth/risk failure can be retried after recovery.
func (s *Store) ReleaseAutomationRunClaim(ctx context.Context, runKey string) {
	if s == nil || s.DB == nil {
		return
	}
	rk := strings.TrimSpace(runKey)
	if rk == "" {
		return
	}
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM automation_runs WHERE run_key = ? AND status = 'claimed'`, rk)
}

func (s *Store) pruneAutomationRuns(ctx context.Context) {
	cutoff := FormatUTCTime(NowUTC().Add(-automationRunMaxAge))
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM automation_runs WHERE created_at < ? AND status != 'claimed'`, cutoff)
	_, _ = s.DB.ExecContext(ctx, `
		DELETE FROM automation_runs
		WHERE id IN (
			SELECT id FROM automation_runs
			WHERE status != 'claimed'
			ORDER BY created_at DESC, id DESC
			LIMIT -1 OFFSET ?
		)
	`, automationRunMaxRows)
}

// ListAutomationRuns returns recent automation runs matching filter along with 24h summary counts.
func (s *Store) ListAutomationRuns(ctx context.Context, f AutomationRunFilter) ([]AutomationRun, map[string]int, error) {
	summary := map[string]int{
		"total_24h":   0,
		"success_24h": 0,
		"failed_24h":  0,
		"skipped_24h": 0,
	}
	if s == nil || s.Reader() == nil {
		return []AutomationRun{}, summary, nil
	}
	if err := EnsureP3Migrations(ctx, s.DB); err != nil {
		return nil, summary, err
	}

	since24h := FormatUTCTime(NowUTC().Add(-24 * time.Hour))
	sumRows, err := s.Reader().QueryContext(ctx, `
		SELECT LOWER(COALESCE(status, '')), COUNT(*)
		FROM automation_runs
		WHERE created_at >= ?
		GROUP BY LOWER(COALESCE(status, ''))
	`, since24h)
	if err == nil {
		for sumRows.Next() {
			var st string
			var cnt int
			if sumRows.Scan(&st, &cnt) == nil {
				summary["total_24h"] += cnt
				switch st {
				case "success":
					summary["success_24h"] += cnt
				case "failed":
					summary["failed_24h"] += cnt
				case "skipped":
					summary["skipped_24h"] += cnt
				}
			}
		}
		_ = sumRows.Close()
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	conds := []string{"1=1"}
	args := []any{}
	if tt := strings.TrimSpace(f.TaskType); tt != "" && tt != "all" {
		conds = append(conds, "task_type = ?")
		args = append(args, tt)
	}
	if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" && st != "all" {
		conds = append(conds, "LOWER(status) = ?")
		args = append(args, st)
	}
	if f.AccountID > 0 {
		conds = append(conds, "account_id = ?")
		args = append(args, f.AccountID)
	}
	if kw := strings.TrimSpace(f.Query); kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, "(target_id LIKE ? OR target_title LIKE ? OR message LIKE ? OR task_type LIKE ?)")
		args = append(args, like, like, like, like)
	}
	args = append(args, limit)

	rows, err := s.Reader().QueryContext(ctx, `
		SELECT id, COALESCE(run_key, ''), task_type, account_id, COALESCE(target_id, ''),
		       COALESCE(target_title, ''), status, COALESCE(message, ''), COALESCE(duration_ms, 0), created_at
		FROM automation_runs
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, summary, err
	}
	defer rows.Close()

	out := []AutomationRun{}
	for rows.Next() {
		var r AutomationRun
		if err := rows.Scan(
			&r.ID, &r.RunKey, &r.TaskType, &r.AccountID, &r.TargetID,
			&r.TargetTitle, &r.Status, &r.Message, &r.DurationMs, &r.CreatedAt,
		); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, summary, rows.Err()
}
