package compliance

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

// UpsertRuleInput represents fields for creating or updating a compliance rule / whitelist entry.
type UpsertRuleInput struct {
	Term           string
	Mode           string
	Category       string
	Severity       string
	Penalty        *int
	Replacement    string
	Reason         string
	EvidenceSource string
	Enabled        *bool
}

// PatchRuleInput represents partial update fields for an existing compliance rule.
type PatchRuleInput struct {
	Term           *string
	Mode           *string
	Category       *string
	Severity       *string
	Penalty        *int
	Replacement    *string
	Reason         *string
	EvidenceSource *string
	Enabled        *bool
}

// EnsureDefaultRules idempotently seeds the 37 built-in compliance rules into SQLite.
func EnsureDefaultRules(ctx context.Context, store *db.Store) error {
	if store == nil || store.DB == nil {
		return nil
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin compliance seed tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO compliance_rules (
			term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare compliance seed: %w", err)
	}
	defer stmt.Close()

	for _, r := range DefaultRules() {
		if _, err := stmt.ExecContext(
			ctx,
			r.Term,
			r.Mode,
			r.Category,
			r.Severity,
			r.Penalty,
			r.Replacement,
			r.Reason,
			r.EvidenceSource,
			boolToInt(r.Enabled),
			nowStr,
			nowStr,
		); err != nil {
			return fmt.Errorf("seed compliance rule %q: %w", r.Term, err)
		}
	}
	return tx.Commit()
}

// LoadActiveRules returns all enabled rules and whitelists from DB.
func LoadActiveRules(ctx context.Context, store *db.Store) ([]Rule, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled
		FROM compliance_rules
		WHERE enabled = 1
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Rule
	for rows.Next() {
		var r Rule
		if err := rows.Scan(
			&r.ID, &r.Term, &r.Mode, &r.Category, &r.Severity,
			&r.Penalty, &r.Replacement, &r.Reason, &r.EvidenceSource, &r.Enabled,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRules lists compliance rules filtered by mode ("all"|""|"rule"|"whitelist").
func ListRules(ctx context.Context, store *db.Store, mode string) ([]types.ComplianceRuleDTO, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM compliance_rules`).Scan(&cnt); err == nil && cnt == 0 {
		if err := EnsureDefaultRules(ctx, store); err != nil {
			return nil, err
		}
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	var (
		rows *sql.Rows
		err  error
	)
	if mode == ModeRule || mode == ModeWhitelist {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
			FROM compliance_rules
			WHERE mode = ?
			ORDER BY id DESC
		`, mode)
	} else {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
			FROM compliance_rules
			ORDER BY CASE WHEN mode = 'whitelist' THEN 0 ELSE 1 END, id DESC
		`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []types.ComplianceRuleDTO{}
	for rows.Next() {
		var item types.ComplianceRuleDTO
		if err := rows.Scan(
			&item.ID, &item.Term, &item.Mode, &item.Category, &item.Severity,
			&item.Penalty, &item.Replacement, &item.Reason, &item.EvidenceSource,
			&item.Enabled, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpsertRule creates or updates a rule/whitelist entry keyed by term.
func UpsertRule(ctx context.Context, store *db.Store, in UpsertRuleInput) (types.ComplianceRuleDTO, error) {
	term := strings.TrimSpace(in.Term)
	if term == "" {
		return types.ComplianceRuleDTO{}, fmt.Errorf("term 不能为空")
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != ModeWhitelist {
		mode = ModeRule
	}
	category := strings.TrimSpace(in.Category)
	if category == "" {
		if mode == ModeWhitelist {
			category = BucketCustom
		} else {
			category = BucketExaggeration
		}
	}
	severity := strings.ToLower(strings.TrimSpace(in.Severity))
	if severity != "high" && severity != "medium" && severity != "low" {
		if category == BucketRedline || category == BucketTrafficDiversion {
			severity = "high"
		} else if mode == ModeWhitelist {
			severity = "low"
		} else {
			severity = "medium"
		}
	}
	penalty := 15
	if in.Penalty != nil {
		penalty = *in.Penalty
	} else if mode == ModeWhitelist {
		penalty = 0
	} else if category == BucketRedline {
		penalty = 50
	} else if category == BucketTrafficDiversion {
		penalty = 40
	} else if category == BucketAISearchBlocked {
		penalty = 20
	}
	evidence := strings.TrimSpace(in.EvidenceSource)
	if evidence == "" {
		evidence = EvidenceCustom
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO compliance_rules (
			term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(term) DO UPDATE SET
			mode = excluded.mode,
			category = excluded.category,
			severity = excluded.severity,
			penalty = excluded.penalty,
			replacement = excluded.replacement,
			reason = excluded.reason,
			evidence_source = excluded.evidence_source,
			enabled = excluded.enabled,
			updated_at = excluded.updated_at
	`, term, mode, category, severity, penalty, strings.TrimSpace(in.Replacement), strings.TrimSpace(in.Reason), evidence, boolToInt(enabled), nowStr, nowStr)
	if err != nil {
		return types.ComplianceRuleDTO{}, err
	}

	return getRuleByTerm(ctx, store, term)
}

// PatchRule updates fields on an existing compliance rule by ID.
func PatchRule(ctx context.Context, store *db.Store, id int64, patch PatchRuleInput) (types.ComplianceRuleDTO, error) {
	existing, err := getRuleByID(ctx, store, id)
	if err != nil {
		return types.ComplianceRuleDTO{}, err
	}
	if patch.Term != nil {
		if t := strings.TrimSpace(*patch.Term); t != "" {
			existing.Term = t
		}
	}
	if patch.Mode != nil {
		m := strings.ToLower(strings.TrimSpace(*patch.Mode))
		if m == ModeRule || m == ModeWhitelist {
			existing.Mode = m
		}
	}
	if patch.Category != nil {
		if c := strings.TrimSpace(*patch.Category); c != "" {
			existing.Category = c
		}
	}
	if patch.Severity != nil {
		sv := strings.ToLower(strings.TrimSpace(*patch.Severity))
		if sv == "high" || sv == "medium" || sv == "low" {
			existing.Severity = sv
		}
	}
	if patch.Penalty != nil {
		existing.Penalty = *patch.Penalty
	}
	if patch.Replacement != nil {
		existing.Replacement = strings.TrimSpace(*patch.Replacement)
	}
	if patch.Reason != nil {
		existing.Reason = strings.TrimSpace(*patch.Reason)
	}
	if patch.EvidenceSource != nil {
		if ev := strings.TrimSpace(*patch.EvidenceSource); ev != "" {
			existing.EvidenceSource = ev
		}
	}
	if patch.Enabled != nil {
		existing.Enabled = *patch.Enabled
	}
	existing.UpdatedAt = db.FormatUTCTime(db.NowUTC())

	_, err = store.DB.ExecContext(ctx, `
		UPDATE compliance_rules
		SET term = ?, mode = ?, category = ?, severity = ?, penalty = ?,
		    replacement = ?, reason = ?, evidence_source = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, existing.Term, existing.Mode, existing.Category, existing.Severity, existing.Penalty,
		existing.Replacement, existing.Reason, existing.EvidenceSource, boolToInt(existing.Enabled), existing.UpdatedAt, id)
	if err != nil {
		return types.ComplianceRuleDTO{}, err
	}
	return existing, nil
}

// DeleteRule removes a compliance rule by ID.
func DeleteRule(ctx context.Context, store *db.Store, id int64) (bool, error) {
	res, err := store.DB.ExecContext(ctx, `DELETE FROM compliance_rules WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// HasRuleTerm checks whether a term already exists in compliance_rules (case-insensitive, mode='rule').
func HasRuleTerm(ctx context.Context, store *db.Store, term string) (bool, error) {
	if store == nil || store.DB == nil {
		return false, nil
	}
	var cnt int
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM compliance_rules
		WHERE LOWER(term) = LOWER(?) AND mode = 'rule'
	`, strings.TrimSpace(term)).Scan(&cnt)
	return cnt > 0, err
}

func scanRuleRow(row *sql.Row) (types.ComplianceRuleDTO, error) {
	var item types.ComplianceRuleDTO
	err := row.Scan(
		&item.ID, &item.Term, &item.Mode, &item.Category, &item.Severity,
		&item.Penalty, &item.Replacement, &item.Reason, &item.EvidenceSource,
		&item.Enabled, &item.CreatedAt, &item.UpdatedAt,
	)
	return item, err
}

func getRuleByID(ctx context.Context, store *db.Store, id int64) (types.ComplianceRuleDTO, error) {
	return scanRuleRow(store.Reader().QueryRowContext(ctx, `
		SELECT id, term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
		FROM compliance_rules WHERE id = ?
	`, id))
}

func getRuleByTerm(ctx context.Context, store *db.Store, term string) (types.ComplianceRuleDTO, error) {
	return scanRuleRow(store.Reader().QueryRowContext(ctx, `
		SELECT id, term, mode, category, severity, penalty, replacement, reason, evidence_source, enabled, created_at, updated_at
		FROM compliance_rules WHERE term = ?
	`, term))
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
