package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	defaultGrowthDailyEditCap = 3
	maxGrowthStartsPerTick    = 2
	defaultCoreEditCooldown   = 7
	growthEvalDuration        = 7 * 24 * time.Hour
)

var growthExperimentsMu sync.Mutex

// GetItemDetailFunc abstracts xianyu.GetItemDetail for unit testing.
type GetItemDetailFunc func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult

// EditOnlineItemFunc abstracts xianyu.EditOnlineItem for unit testing.
type EditOnlineItemFunc func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult

// ImageGenerateFunc abstracts GenerateListingImage for unit testing.
type ImageGenerateFunc func(ctx context.Context, cfg ImageGenConfig, title, category, styleHint, staticRoot string) (string, []byte, error)

// GrowthOptimizerOptions configures one growth copy & image optimization tick.
type GrowthOptimizerOptions struct {
	DefaultAutomationEnabled bool
	NowFn                    func() time.Time
	RiskGuard                *xianyu.RiskGuard
	NotifySvc                *notify.Service
	AIConfig                 xianyu.AIConfig
	ImageGenConfig           ImageGenConfig
	ImageOCRConfig           *compliance.ImageOCRConfig
	StaticRoot               string
	GetDetailFn              GetItemDetailFunc
	EditItemFn               EditOnlineItemFunc
	LoadImageFn              ImageLoaderFunc
	GenerateImageFn          ImageGenerateFunc
	ComplianceScanFn         ComplianceScanner
}

// GrowthOptimizerReport summarizes one RunGrowthExperimentsTick execution.
type GrowthOptimizerReport struct {
	SkippedReason  string `json:"skipped_reason,omitempty"`
	Evaluated      int    `json:"evaluated"`
	Won            int    `json:"won"`
	RolledBack     int    `json:"rolled_back"`
	RollbackFailed int    `json:"rollback_failed"`
	Started        int    `json:"started"`
	PlaybooksUsed  int    `json:"playbooks_used"`
}

type baselineMetrics struct {
	Days             int     `json:"days"`
	TotalExposure    int     `json:"total_exposure"`
	TotalViews       int     `json:"total_views"`
	TotalWants       int     `json:"total_wants"`
	TotalOrders      int     `json:"total_orders"`
	AvgDailyExposure float64 `json:"avg_daily_exposure"`
	AvgDailyView     float64 `json:"avg_daily_view"`
	WantRate         float64 `json:"want_rate"`
}

type growthBeforeSnapshot struct {
	AccountID        int64           `json:"account_id"`
	ItemID           string          `json:"item_id"`
	ProductID        *int64          `json:"product_id,omitempty"`
	Title            string          `json:"title"`
	Description      string          `json:"description"`
	PriceCNY         float64         `json:"price_cny"`
	ImageURLs        []string        `json:"image_urls"`
	ImageAltered     bool            `json:"image_altered"`
	BackupImagePaths []string        `json:"backup_image_paths,omitempty"`
	Baseline7d       baselineMetrics `json:"baseline_7d"`
}

type experimentResultMeta struct {
	Outcome        string  `json:"outcome,omitempty"`
	Reason         string  `json:"reason,omitempty"`
	PlaybookID     int64   `json:"playbook_id,omitempty"`
	PlaybookTitle  string  `json:"playbook_title,omitempty"`
	ImageSource    string  `json:"image_source,omitempty"`
	ImageAltered   bool    `json:"image_altered"`
	NewTitle       string  `json:"new_title,omitempty"`
	CompletedDays  int     `json:"completed_days,omitempty"`
	PostAvgExpo    float64 `json:"post_avg_exposure,omitempty"`
	PostAvgView    float64 `json:"post_avg_view,omitempty"`
	PostWantRate   float64 `json:"post_want_rate,omitempty"`
	PostOrders     int     `json:"post_orders,omitempty"`
	RollbackError  string  `json:"rollback_error,omitempty"`
}

// EnsureDefaultPlaybooks idempotently seeds baseline Xianyu optimization playbooks.
func EnsureDefaultPlaybooks(ctx context.Context, store *db.Store) error {
	if store == nil || store.DB == nil {
		return errors.New("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	defaults := []struct {
		channel     string
		category    string
		patternType string
		title       string
		ruleJSON    string
	}{
		{
			channel:     "xianyu",
			category:    "",
			patternType: "copy_seo",
			title:       "标题前12字核心词+自动秒发",
			ruleJSON:    `{"target":"low_exposure","title_prefix":"【现货直发】","focus":"将核心品类词、周期规格、站内交付等高搜索权重词前置到标题前12字，控制30字内"}`,
		},
		{
			channel:     "xianyu",
			category:    "",
			patternType: "copy_conversion",
			title:       "结构化权益+质保说明详情",
			ruleJSON:    `{"target":"low_conversion","sections":["核心权益","适用场景","交付流程","售后保障"],"focus":"首屏明确交付方式与质保规则，打消买家疑虑提升想要转化率"}`,
		},
		{
			channel:     "xianyu",
			category:    "",
			patternType: "image_cover",
			title:       "高对比度主图替换/生图",
			ruleJSON:    `{"target":"both","prefer":["preset_rotate","supplier_feed","ai_image_gen"],"focus":"优化首图视觉对比度并保留现有附图（最多9张），提升搜索列表点击率"}`,
		},
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	for _, d := range defaults {
		var existingID int64
		err := store.Reader().QueryRowContext(ctx, `
			SELECT id FROM optimization_playbooks
			WHERE channel = ? AND title = ?
			LIMIT 1
		`, d.channel, d.title).Scan(&existingID)
		if err == nil && existingID > 0 {
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check playbook %q: %w", d.title, err)
		}
		if _, insErr := store.DB.ExecContext(ctx, `
			INSERT INTO optimization_playbooks (
				channel, category, pattern_type, title, rule_json,
				win_count, loss_count, confidence, active, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, 0, 0, 0.5, 1, ?, ?)
		`, d.channel, d.category, d.patternType, d.title, d.ruleJSON, nowStr, nowStr); insErr != nil {
			return fmt.Errorf("seed default playbook %q: %w", d.title, insErr)
		}
	}
	return nil
}

// ListGrowthExperiments returns recent growth_experiments rows (optionally filtered by status).
func ListGrowthExperiments(ctx context.Context, store *db.Store, status string, limit int) ([]db.GrowthExperiment, error) {
	if store == nil || store.Reader() == nil {
		return nil, errors.New("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure autopilot migrations: %w", err)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	conds := []string{"1=1"}
	args := []any{}
	if s := strings.TrimSpace(status); s != "" {
		conds = append(conds, "LOWER(status) = LOWER(?)")
		args = append(args, s)
	}
	args = append(args, limit)

	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, channel, experiment_type, hypothesis, target_ref, budget_bucket,
		       budget_cap_cny, before_snapshot_json, success_metric, kill_condition,
		       status, result_json, start_at, eval_at, ended_at, created_at, updated_at
		FROM growth_experiments
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query growth_experiments: %w", err)
	}
	defer rows.Close()

	var out []db.GrowthExperiment
	for rows.Next() {
		var ge db.GrowthExperiment
		var startAt, evalAt, endedAt sql.NullString
		if scanErr := rows.Scan(
			&ge.ID, &ge.Channel, &ge.ExperimentType, &ge.Hypothesis, &ge.TargetRef,
			&ge.BudgetBucket, &ge.BudgetCapCNY, &ge.BeforeSnapshotJSON, &ge.SuccessMetric,
			&ge.KillCondition, &ge.Status, &ge.ResultJSON, &startAt, &evalAt, &endedAt,
			&ge.CreatedAt, &ge.UpdatedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan growth_experiment: %w", scanErr)
		}
		if startAt.Valid {
			v := startAt.String
			ge.StartAt = &v
		}
		if evalAt.Valid {
			v := evalAt.String
			ge.EvalAt = &v
		}
		if endedAt.Valid {
			v := endedAt.String
			ge.EndedAt = &v
		}
		out = append(out, ge)
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, fmt.Errorf("iterate growth_experiments: %w", rErr)
	}
	return out, nil
}

// ListOptimizationPlaybooks returns optimization_playbooks ordered by active status and confidence.
func ListOptimizationPlaybooks(ctx context.Context, store *db.Store, activeOnly bool) ([]db.OptimizationPlaybook, error) {
	if store == nil || store.Reader() == nil {
		return nil, errors.New("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	cond := ""
	if activeOnly {
		cond = "WHERE active = 1"
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, channel, category, pattern_type, title, rule_json,
		       win_count, loss_count, confidence, active, created_at, updated_at
		FROM optimization_playbooks
		`+cond+`
		ORDER BY active DESC, confidence DESC, win_count DESC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query optimization_playbooks: %w", err)
	}
	defer rows.Close()

	var out []db.OptimizationPlaybook
	for rows.Next() {
		var pb db.OptimizationPlaybook
		var activeInt int
		if scanErr := rows.Scan(
			&pb.ID, &pb.Channel, &pb.Category, &pb.PatternType, &pb.Title, &pb.RuleJSON,
			&pb.WinCount, &pb.LossCount, &pb.Confidence, &activeInt, &pb.CreatedAt, &pb.UpdatedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan optimization_playbook: %w", scanErr)
		}
		pb.Active = activeInt != 0
		out = append(out, pb)
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, fmt.Errorf("iterate optimization_playbooks: %w", rErr)
	}
	return out, nil
}

// RunGrowthExperimentsTick evaluates running copy/image experiments (triggering early kill-condition
// or 7-day metric evaluation & automatic rollback) and proposes/starts new experiments for
// low-exposure or low-conversion listings respecting cooldowns, compliance, and risk limits.
func RunGrowthExperimentsTick(ctx context.Context, store *db.Store, opts GrowthOptimizerOptions) (*GrowthOptimizerReport, error) {
	growthExperimentsMu.Lock()
	defer growthExperimentsMu.Unlock()

	rep := &GrowthOptimizerReport{}
	if store == nil || store.DB == nil {
		return rep, errors.New("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return rep, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	// Fail-closed runtime gating: requires automation_enabled=true AND growth_autopilot_enabled=true.
	autoEnabled, aErr := store.IsAutomationEnabled(ctx, opts.DefaultAutomationEnabled)
	if aErr != nil {
		return rep, fmt.Errorf("read automation_enabled: %w", aErr)
	}
	if !autoEnabled {
		rep.SkippedReason = "automation_disabled"
		return rep, nil
	}
	growthEnabled, gErr := store.IsGrowthAutopilotEnabled(ctx, false)
	if gErr != nil {
		return rep, fmt.Errorf("read growth_autopilot_enabled: %w", gErr)
	}
	if !growthEnabled {
		rep.SkippedReason = "growth_autopilot_disabled"
		return rep, nil
	}

	nowUTC := db.NowUTC()
	if opts.NowFn != nil {
		nowUTC = opts.NowFn().UTC()
	}

	if err := EnsureDefaultPlaybooks(ctx, store); err != nil {
		return rep, err
	}

	if opts.GetDetailFn == nil {
		opts.GetDetailFn = xianyu.GetItemDetail
	}
	if opts.EditItemFn == nil {
		opts.EditItemFn = xianyu.EditOnlineItem
	}
	if opts.LoadImageFn == nil {
		opts.LoadImageFn = defaultLoadImageBytes
	}
	if opts.GenerateImageFn == nil {
		opts.GenerateImageFn = GenerateListingImage
	}
	if opts.ComplianceScanFn == nil {
		opts.ComplianceScanFn = func(c context.Context, title, desc string) (compliance.ScanResult, error) {
			return compliance.ScanContentWithStore(c, store, title, desc)
		}
	}
	if !opts.ImageGenConfig.IsConfigured() && opts.ImageGenConfig.HTTPClient == nil {
		opts.ImageGenConfig = LoadImageGenConfig(ctx, store, opts.AIConfig)
	}
	if strings.TrimSpace(opts.StaticRoot) == "" {
		opts.StaticRoot = "data"
	}

	if err := evaluateRunningExperiments(ctx, store, opts, nowUTC, rep); err != nil {
		return rep, err
	}
	if ctx.Err() != nil {
		return rep, nil
	}
	if err := proposeAndStartExperiments(ctx, store, opts, nowUTC, rep); err != nil {
		return rep, err
	}
	return rep, nil
}

func evaluateRunningExperiments(
	ctx context.Context,
	store *db.Store,
	opts GrowthOptimizerOptions,
	nowUTC time.Time,
	rep *GrowthOptimizerReport,
) error {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, experiment_type, target_ref, before_snapshot_json, result_json, start_at, eval_at
		FROM growth_experiments
		WHERE channel = 'xianyu' AND status = 'running'
		ORDER BY id ASC
	`)
	if err != nil {
		return fmt.Errorf("query running growth_experiments: %w", err)
	}
	type runningRow struct {
		id         int64
		expType    string
		targetRef  string
		beforeJSON string
		resultJSON string
		startAt    sql.NullString
		evalAt     sql.NullString
	}
	var list []runningRow
	for rows.Next() {
		var r runningRow
		if scanErr := rows.Scan(&r.id, &r.expType, &r.targetRef, &r.beforeJSON, &r.resultJSON, &r.startAt, &r.evalAt); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan running growth_experiment: %w", scanErr)
		}
		list = append(list, r)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate running growth_experiments: %w", rErr)
	}
	_ = rows.Close()

	todayCST := nowUTC.In(cstZone).Format("2006-01-02")

	for _, exp := range list {
		if ctx.Err() != nil {
			break
		}
		var snap growthBeforeSnapshot
		if uErr := json.Unmarshal([]byte(strings.TrimSpace(exp.beforeJSON)), &snap); uErr != nil {
			slog.Warn("invalid before_snapshot_json on growth experiment", "exp_id", exp.id, "error", uErr)
			continue
		}
		if snap.AccountID <= 0 || strings.TrimSpace(snap.ItemID) == "" {
			accID, itemID := parseTargetRef(exp.targetRef)
			if snap.AccountID <= 0 {
				snap.AccountID = accID
			}
			if strings.TrimSpace(snap.ItemID) == "" {
				snap.ItemID = itemID
			}
		}
		var meta experimentResultMeta
		_ = json.Unmarshal([]byte(strings.TrimSpace(exp.resultJSON)), &meta)

		startAt := nowUTC
		if exp.startAt.Valid && strings.TrimSpace(exp.startAt.String) != "" {
			if t, pErr := db.ParseUTCTime(exp.startAt.String); pErr == nil {
				startAt = t
			}
		}
		evalAt := startAt.Add(growthEvalDuration)
		if exp.evalAt.Valid && strings.TrimSpace(exp.evalAt.String) != "" {
			if t, pErr := db.ParseUTCTime(exp.evalAt.String); pErr == nil {
				evalAt = t
			}
		}
		startDateCST := startAt.In(cstZone).Format("2006-01-02")
		isMature := !nowUTC.Before(evalAt)

		// Early kill-condition uses strictly completed post-start days: metric_date > startDateCST AND metric_date < todayCST,
		// requiring >= 2 completed days to avoid intra-day delta skew.
		postCompleted, cErr := queryPostExperimentMetrics(ctx, store, snap.AccountID, snap.ItemID, startDateCST, todayCST, true, false)
		if cErr != nil {
			return cErr
		}

		if !isMature {
			if postCompleted.days < 2 {
				continue
			}
			killHit, killReason := checkEarlyKillCondition(snap.Baseline7d, postCompleted)
			if !killHit {
				continue
			}
			rep.Evaluated++
			meta.CompletedDays = postCompleted.days
			meta.PostAvgExpo = postCompleted.avgDailyExpo
			meta.PostAvgView = postCompleted.avgDailyView
			meta.PostWantRate = postCompleted.wantRate
			if rbErr := rollbackExperiment(ctx, store, opts, exp.id, snap, &meta, killReason, nowUTC, rep); rbErr != nil {
				return rbErr
			}
			continue
		}

		// Mature 7-day evaluation: prefer completed days (> startDateCST AND < todayCST),
		// falling back to > startDateCST, then >= startDateCST only if 7 days elapsed with zero > startDateCST rows.
		postEval := postCompleted
		if postEval.days == 0 {
			postEval, cErr = queryPostExperimentMetrics(ctx, store, snap.AccountID, snap.ItemID, startDateCST, todayCST, false, false)
			if cErr != nil {
				return cErr
			}
			if postEval.days == 0 {
				postEval, cErr = queryPostExperimentMetrics(ctx, store, snap.AccountID, snap.ItemID, startDateCST, todayCST, false, true)
				if cErr != nil {
					return cErr
				}
			}
		}
		postOrders := countItemOrdersSince(ctx, store, snap.AccountID, snap.ItemID, startAt)

		rep.Evaluated++
		meta.CompletedDays = postEval.days
		meta.PostAvgExpo = postEval.avgDailyExpo
		meta.PostAvgView = postEval.avgDailyView
		meta.PostWantRate = postEval.wantRate
		meta.PostOrders = postOrders

		won, evalReason := evaluateExperimentImprovement(exp.expType, snap.Baseline7d, postEval, postOrders)
		if won {
			if err := markExperimentWon(ctx, store, opts, exp.id, snap, &meta, evalReason, nowUTC, rep); err != nil {
				return err
			}
		} else {
			if err := rollbackExperiment(ctx, store, opts, exp.id, snap, &meta, evalReason, nowUTC, rep); err != nil {
				return err
			}
		}
	}
	return nil
}

type experimentMetricWindow struct {
	days        int
	totalExpo   int
	totalView   int
	totalWant   int
	avgDailyExpo float64
	avgDailyView float64
	wantRate    float64
	allDegraded  bool
}

func queryPostExperimentMetrics(
	ctx context.Context,
	store *db.Store,
	accountID int64,
	itemID, startDateCST, todayCST string,
	strictBeforeToday bool,
	includeStartDate bool,
) (experimentMetricWindow, error) {
	var out experimentMetricWindow
	dateCmp := "metric_date > ?"
	if includeStartDate {
		dateCmp = "metric_date >= ?"
	}
	query := `
		SELECT COALESCE(delta_exposure, 0), COALESCE(delta_view, 0), COALESCE(delta_want, 0), COALESCE(exposure_degraded, 0)
		FROM item_daily_metrics
		WHERE account_id = ? AND item_id = ? AND ` + dateCmp
	args := []any{accountID, itemID, startDateCST}
	if strictBeforeToday {
		query += ` AND metric_date < ?`
		args = append(args, todayCST)
	}
	query += ` ORDER BY metric_date ASC`

	rows, err := store.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return out, fmt.Errorf("query post experiment metrics: %w", err)
	}
	defer rows.Close()

	degradedDays := 0
	nonDegradedDays := 0
	for rows.Next() {
		var de, dv, dw, deg int
		if scanErr := rows.Scan(&de, &dv, &dw, &deg); scanErr != nil {
			return out, fmt.Errorf("scan post experiment metric: %w", scanErr)
		}
		out.days++
		if deg == 0 {
			out.totalExpo += de
			nonDegradedDays++
		} else {
			degradedDays++
		}
		out.totalView += dv
		out.totalWant += dw
	}
	if rErr := rows.Err(); rErr != nil {
		return out, fmt.Errorf("iterate post experiment metrics: %w", rErr)
	}
	if out.days > 0 {
		if nonDegradedDays > 0 {
			out.avgDailyExpo = round2(float64(out.totalExpo) / float64(nonDegradedDays))
		}
		out.avgDailyView = round2(float64(out.totalView) / float64(out.days))
		out.allDegraded = degradedDays == out.days
	}
	if out.totalView > 0 {
		out.wantRate = round2(float64(out.totalWant) / float64(out.totalView) * 100.0)
	}
	return out, nil
}

func checkEarlyKillCondition(base baselineMetrics, post experimentMetricWindow) (bool, string) {
	if post.days < 2 {
		return false, ""
	}
	if !post.allDegraded && base.AvgDailyExposure >= 10 && post.avgDailyExpo <= base.AvgDailyExposure*0.50 {
		return true, fmt.Sprintf("触发止损条件：连续 %d 个完整日均曝光 %.1f <= 基线 %.1f 的 50%%", post.days, post.avgDailyExpo, base.AvgDailyExposure)
	}
	if base.AvgDailyView >= 10 && post.avgDailyView <= base.AvgDailyView*0.50 {
		return true, fmt.Sprintf("触发止损条件：连续 %d 个完整日均浏览 %.1f <= 基线 %.1f 的 50%%", post.days, post.avgDailyView, base.AvgDailyView)
	}
	return false, ""
}

func evaluateExperimentImprovement(expType string, base baselineMetrics, post experimentMetricWindow, postOrders int) (bool, string) {
	if post.days == 0 && postOrders <= base.TotalOrders {
		return false, "7日评估窗口内缺少有效指标增长数据"
	}

	expoImproved := (!post.allDegraded && post.avgDailyExpo >= math.Max(base.AvgDailyExposure*1.15, base.AvgDailyExposure+3.0)) ||
		post.avgDailyView >= math.Max(base.AvgDailyView*1.15, base.AvgDailyView+1.0)
	convImproved := post.wantRate >= math.Max(base.WantRate*1.15, base.WantRate+0.5) || postOrders > base.TotalOrders

	switch strings.ToLower(strings.TrimSpace(expType)) {
	case "low_exposure":
		if expoImproved {
			return true, fmt.Sprintf("曝光/浏览提升达标（日均曝光 %.1f vs 基线 %.1f，日均浏览 %.1f vs 基线 %.1f）",
				post.avgDailyExpo, base.AvgDailyExposure, post.avgDailyView, base.AvgDailyView)
		}
		return false, fmt.Sprintf("7日曝光与浏览未达标（日均曝光 %.1f vs 基线 %.1f，日均浏览 %.1f vs 基线 %.1f）",
			post.avgDailyExpo, base.AvgDailyExposure, post.avgDailyView, base.AvgDailyView)
	case "low_conversion":
		if convImproved {
			return true, fmt.Sprintf("转化指标提升达标（想要率 %.2f%% vs 基线 %.2f%%，成交 %d vs 基线 %d）",
				post.wantRate, base.WantRate, postOrders, base.TotalOrders)
		}
		return false, fmt.Sprintf("7日想要率与成交未达标（想要率 %.2f%% vs 基线 %.2f%%，成交 %d vs 基线 %d）",
			post.wantRate, base.WantRate, postOrders, base.TotalOrders)
	default:
		if expoImproved || convImproved {
			return true, "7日实验指标综合达标"
		}
		return false, "7日实验指标未明显改善"
	}
}

func markExperimentWon(
	ctx context.Context,
	store *db.Store,
	opts GrowthOptimizerOptions,
	expID int64,
	snap growthBeforeSnapshot,
	meta *experimentResultMeta,
	reason string,
	nowUTC time.Time,
	rep *GrowthOptimizerReport,
) error {
	nowStr := db.FormatUTCTime(nowUTC)
	meta.Outcome = "won"
	meta.Reason = reason
	resBytes, _ := json.Marshal(meta)

	if _, err := store.DB.ExecContext(ctx, `
		UPDATE growth_experiments
		SET status = 'won', ended_at = ?, result_json = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, string(resBytes), nowStr, expID); err != nil {
		return fmt.Errorf("mark growth_experiment %d won: %w", expID, err)
	}
	if meta.PlaybookID > 0 {
		if err := updatePlaybookOutcome(ctx, store, meta.PlaybookID, true, nowStr); err != nil {
			slog.Warn("update playbook win count failed", "playbook_id", meta.PlaybookID, "error", err)
		}
	}
	if err := store.LogAudit(ctx, "autopilot", "growth.experiment_won", fmt.Sprintf("exp=%d item=%s reason=%s", expID, snap.ItemID, reason)); err != nil {
		slog.Warn("log growth.experiment_won failed", "exp_id", expID, "error", err)
	}
	if opts.NotifySvc != nil {
		nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		opts.NotifySvc.Send(nCtx, "publish_result", "商品优化实验胜出",
			fmt.Sprintf("实验 `#%d`（商品 `%s`）7日评估胜出：**%s**，已保留优化方案并提升策略置信度。", expID, snap.ItemID, reason), false)
		cancel()
	}
	rep.Won++
	return nil
}

func rollbackExperiment(
	ctx context.Context,
	store *db.Store,
	opts GrowthOptimizerOptions,
	expID int64,
	snap growthBeforeSnapshot,
	meta *experimentResultMeta,
	reason string,
	nowUTC time.Time,
	rep *GrowthOptimizerReport,
) error {
	nowStr := db.FormatUTCTime(nowUTC)

	cookie, keepaliveStat, accEnabled, accErr := loadAccountCookieForGrowth(ctx, store, snap.AccountID)
	if accErr != nil || !accEnabled || strings.TrimSpace(cookie) == "" {
		return markRollbackFailed(ctx, store, expID, snap, meta, reason, "账号不存在、已停用或 Cookie 无法解密", nowStr, rep)
	}
	if keepaliveStat == "risk_blocked" || keepaliveStat == "expired" {
		slog.Warn("growth rollback deferred due to account keepalive status", "exp_id", expID, "account_id", snap.AccountID, "status", keepaliveStat)
		return nil
	}
	if opts.RiskGuard != nil {
		if rlErr := opts.RiskGuard.EnforceAccountRateLimit(ctx, snap.AccountID, 0); rlErr != nil {
			slog.Warn("growth rollback deferred by risk guard", "exp_id", expID, "account_id", snap.AccountID, "error", rlErr)
			return nil
		}
	}

	editParams := &xianyu.ItemEditParams{
		Title:       &snap.Title,
		Description: &snap.Description,
		StaticRoot:  opts.StaticRoot,
	}
	// Image Rollback Invariant: ONLY set ImagePaths when image_altered == true;
	// copy-only experiments MUST leave ImagePaths nil so live gallery is preserved untouched.
	var restoredImageURLs []string
	if snap.ImageAltered {
		restoredImageURLs = selectRollbackImagePaths(opts.StaticRoot, snap.BackupImagePaths, snap.ImageURLs)
		if len(restoredImageURLs) > 0 {
			editParams.ImagePaths = restoredImageURLs
		}
	}

	editRes := opts.EditItemFn(ctx, cookie, snap.ItemID, editParams, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(store, snap.AccountID),
	})
	if editRes == nil || !editRes.Success {
		errMsg := "EditOnlineItem 回滚调用失败"
		if editRes != nil && strings.TrimSpace(editRes.Message) != "" {
			errMsg = strings.TrimSpace(editRes.Message)
		}
		if opts.RiskGuard != nil && editRes != nil {
			opts.RiskGuard.InspectPlatformResultForRisk(ctx, store, snap.AccountID, map[string]any{
				"success": false,
				"message": errMsg,
				"raw":     editRes.Raw,
			})
		}
		if IsRiskError(errMsg) {
			slog.Warn("growth rollback hit risk error, deferring", "exp_id", expID, "item_id", snap.ItemID, "error", errMsg)
			return nil
		}
		if isTerminalItemMissingError(errMsg) {
			return markRollbackFailed(ctx, store, expID, snap, meta, reason, errMsg, nowStr, rep)
		}
		// Keep status='running' for transient MTOP error so a subsequent tick can retry rollback.
		slog.Warn("growth rollback transient failure, will retry", "exp_id", expID, "item_id", snap.ItemID, "error", errMsg)
		return nil
	}

	// Persist post-EditItemFn DB state using WithoutCancel so caller ctx cancellation
	// cannot leave Xianyu and SQLite out of sync.
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelPersist()

	// Update platform_items back to snapshot copy (and images only if image_altered == true).
	if snap.ImageAltered && len(restoredImageURLs) > 0 {
		finalImgs := restoredImageURLs
		if len(editRes.UploadedImageURLs) > 0 {
			finalImgs = editRes.UploadedImageURLs
		}
		imgJSON, _ := json.Marshal(finalImgs)
		if _, uErr := store.DB.ExecContext(persistCtx, `
			UPDATE platform_items
			SET title = ?, description = ?, image_urls_json = ?, last_core_edit_at = ?, updated_at = ?
			WHERE account_id = ? AND item_id = ?
		`, snap.Title, snap.Description, string(imgJSON), nowStr, nowStr, snap.AccountID, snap.ItemID); uErr != nil {
			slog.Warn("update platform_items after image rollback failed", "item_id", snap.ItemID, "error", uErr)
		}
	} else {
		if _, uErr := store.DB.ExecContext(persistCtx, `
			UPDATE platform_items
			SET title = ?, description = ?, last_core_edit_at = ?, updated_at = ?
			WHERE account_id = ? AND item_id = ?
		`, snap.Title, snap.Description, nowStr, nowStr, snap.AccountID, snap.ItemID); uErr != nil {
			slog.Warn("update platform_items after copy rollback failed", "item_id", snap.ItemID, "error", uErr)
		}
	}

	meta.Outcome = "rolled_back"
	meta.Reason = reason
	resBytes, _ := json.Marshal(meta)
	if _, err := store.DB.ExecContext(persistCtx, `
		UPDATE growth_experiments
		SET status = 'rolled_back', ended_at = ?, result_json = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, string(resBytes), nowStr, expID); err != nil {
		return fmt.Errorf("mark growth_experiment %d rolled_back: %w", expID, err)
	}
	if meta.PlaybookID > 0 {
		if err := updatePlaybookOutcome(persistCtx, store, meta.PlaybookID, false, nowStr); err != nil {
			slog.Warn("update playbook loss count failed", "playbook_id", meta.PlaybookID, "error", err)
		}
	}
	if err := store.LogAudit(persistCtx, "autopilot", "growth.experiment_rollback", fmt.Sprintf("exp=%d item=%s image_altered=%v reason=%s", expID, snap.ItemID, snap.ImageAltered, reason)); err != nil {
		slog.Warn("log growth.experiment_rollback failed", "exp_id", expID, "error", err)
	}
	if opts.NotifySvc != nil {
		nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		opts.NotifySvc.Send(nCtx, "publish_result", "商品优化实验已自动回滚",
			fmt.Sprintf("实验 `#%d`（商品 `%s`）因 **%s** 已自动回滚至实验前版本。", expID, snap.ItemID, reason), false)
		cancel()
	}
	rep.RolledBack++
	return nil
}

func markRollbackFailed(
	ctx context.Context,
	store *db.Store,
	expID int64,
	snap growthBeforeSnapshot,
	meta *experimentResultMeta,
	evalReason string,
	rollbackErr string,
	nowStr string,
	rep *GrowthOptimizerReport,
) error {
	meta.Outcome = "rollback_failed"
	meta.Reason = evalReason
	meta.RollbackError = rollbackErr
	resBytes, _ := json.Marshal(meta)
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE growth_experiments
		SET status = 'rollback_failed', ended_at = ?, result_json = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, string(resBytes), nowStr, expID); err != nil {
		return fmt.Errorf("mark growth_experiment %d rollback_failed: %w", expID, err)
	}
	if meta.PlaybookID > 0 {
		if uErr := updatePlaybookOutcome(ctx, store, meta.PlaybookID, false, nowStr); uErr != nil {
			slog.Warn("update playbook loss count on rollback_failed failed", "playbook_id", meta.PlaybookID, "error", uErr)
		}
	}
	if aErr := store.LogAudit(ctx, "autopilot", "growth.experiment_rollback_failed", fmt.Sprintf("exp=%d item=%s err=%s", expID, snap.ItemID, rollbackErr)); aErr != nil {
		slog.Warn("log growth.experiment_rollback_failed failed", "exp_id", expID, "error", aErr)
	}
	rep.RollbackFailed++
	return nil
}

func selectRollbackImagePaths(staticRoot string, backupPaths, originalURLs []string) []string {
	var out []string
	for _, p := range backupPaths {
		if full, ok := resolveSafeLocalAsset(staticRoot, p); ok {
			if info, err := os.Stat(full); err == nil && !info.IsDir() && info.Size() > 0 {
				out = append(out, strings.TrimSpace(p))
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, u := range originalURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func updatePlaybookOutcome(ctx context.Context, store *db.Store, playbookID int64, won bool, nowStr string) error {
	var winCount, lossCount int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(win_count, 0), COALESCE(loss_count, 0)
		FROM optimization_playbooks WHERE id = ?
	`, playbookID).Scan(&winCount, &lossCount); err != nil {
		return err
	}
	if won {
		winCount++
	} else {
		lossCount++
	}
	total := winCount + lossCount
	conf := 0.5
	if total > 0 {
		conf = round4(float64(winCount) / float64(total))
	}
	active := 1
	if lossCount >= 3 && conf < 0.25 {
		active = 0
	}
	_, err := store.DB.ExecContext(ctx, `
		UPDATE optimization_playbooks
		SET win_count = ?, loss_count = ?, confidence = ?, active = ?, updated_at = ?
		WHERE id = ?
	`, winCount, lossCount, conf, active, nowStr, playbookID)
	return err
}

func proposeAndStartExperiments(
	ctx context.Context,
	store *db.Store,
	opts GrowthOptimizerOptions,
	nowUTC time.Time,
	rep *GrowthOptimizerReport,
) error {
	nowCST := nowUTC.In(cstZone)
	dayStartUTC := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, cstZone).UTC()
	dailyCap := loadGrowthDailyEditCap(ctx, store)
	startedToday, err := countGrowthStartedSince(ctx, store, dayStartUTC)
	if err != nil {
		return err
	}
	if startedToday >= dailyCap {
		if rep.Evaluated == 0 && rep.SkippedReason == "" {
			rep.SkippedReason = "daily_edit_cap_reached"
		}
		return nil
	}

	cooldownDays := loadGrowthCooldownDays(ctx, store)
	playbooks, err := ListOptimizationPlaybooks(ctx, store, true)
	if err != nil {
		return err
	}
	if len(playbooks) == 0 {
		return nil
	}

	rows, err := store.Reader().QueryContext(ctx, `
		SELECT pi.account_id, pi.item_id, pi.product_id, COALESCE(pi.title, ''), COALESCE(pi.description, ''),
		       pi.price_cny, COALESCE(pi.image_urls_json, '[]'), COALESCE(pi.exposure_count, 0),
		       COALESCE(pi.view_count, 0), COALESCE(pi.want_count, 0), pi.last_core_edit_at, pi.created_at,
		       a.cookie, COALESCE(a.keepalive_status, '')
		FROM platform_items pi
		JOIN accounts a ON a.id = pi.account_id
		WHERE LOWER(pi.status) = 'online'
		  AND a.enabled = 1
		  AND a.seller_type != 'channel'
		  AND TRIM(a.cookie) != ''
		  AND COALESCE(a.keepalive_status, '') NOT IN ('risk_blocked', 'expired')
		  AND COALESCE(pi.oos_protected, 0) = 0
		  AND NOT EXISTS (
		      SELECT 1 FROM growth_experiments ge
		      WHERE ge.target_ref = (pi.account_id || ':' || pi.item_id)
		        AND ge.status IN ('proposed', 'running')
		  )
		ORDER BY pi.view_count ASC, pi.id ASC
		LIMIT 50
	`)
	if err != nil {
		return fmt.Errorf("query growth optimization candidates: %w", err)
	}

	type itemCand struct {
		accountID      int64
		itemID         string
		productID      sql.NullInt64
		title          string
		description    string
		priceCNY       float64
		imageURLsJSON  string
		exposureCount  int
		viewCount      int
		wantCount      int
		lastCoreEditAt sql.NullString
		createdAt      sql.NullString
		rawCookie      string
		keepaliveStat  string
	}
	var cands []itemCand
	for rows.Next() {
		var c itemCand
		if scanErr := rows.Scan(
			&c.accountID, &c.itemID, &c.productID, &c.title, &c.description,
			&c.priceCNY, &c.imageURLsJSON, &c.exposureCount,
			&c.viewCount, &c.wantCount, &c.lastCoreEditAt, &c.createdAt,
			&c.rawCookie, &c.keepaliveStat,
		); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan growth candidate: %w", scanErr)
		}
		cands = append(cands, c)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate growth candidates: %w", rErr)
	}
	_ = rows.Close()

	cooldownCutoff := nowUTC.Add(-time.Duration(cooldownDays) * 24 * time.Hour)
	todayCST := nowCST.Format("2006-01-02")

	for _, cand := range cands {
		if ctx.Err() != nil {
			break
		}
		if rep.Started >= maxGrowthStartsPerTick || startedToday+rep.Started >= dailyCap {
			break
		}

		// Enforce core_edit_cooldown_days (default 7 days); fail closed on unparseable timestamp.
		if cand.lastCoreEditAt.Valid && strings.TrimSpace(cand.lastCoreEditAt.String) != "" {
			lastEdit, pErr := db.ParseUTCTime(cand.lastCoreEditAt.String)
			if pErr != nil {
				slog.Warn("growth optimizer invalid last_core_edit_at, skipping item fail-closed",
					"account_id", cand.accountID, "item_id", cand.itemID, "raw", cand.lastCoreEditAt.String, "error", pErr)
				continue
			}
			if lastEdit.After(cooldownCutoff) {
				continue
			}
		}

		if opts.RiskGuard != nil {
			if open, _ := opts.RiskGuard.IsCircuitOpen(cand.accountID); open {
				continue
			}
		}
		if paused, _ := isPolishRiskPaused(ctx, store, cand.accountID, nowUTC); paused {
			continue
		}

		cookie, decErr := store.OpenCookie(cand.rawCookie)
		if decErr != nil {
			slog.Warn("growth optimizer decrypt account cookie failed", "account_id", cand.accountID, "error", decErr)
			continue
		}
		if strings.TrimSpace(cookie) == "" {
			continue
		}

		daysOnline := 0
		if cand.createdAt.Valid && strings.TrimSpace(cand.createdAt.String) != "" {
			if ct, pErr := db.ParseUTCTime(cand.createdAt.String); pErr == nil {
				daysOnline = int(nowUTC.Sub(ct).Hours() / 24)
			}
		}

		base := computeBaseline7d(ctx, store, cand.accountID, cand.itemID, todayCST, nowUTC, cand.exposureCount, cand.viewCount, cand.wantCount, daysOnline)
		expType := classifyCandidateExperiment(base, daysOnline)
		if expType == "" {
			continue
		}

		// Fetch live gallery/copy snapshot via GetItemDetail so existing gallery photos are never lost.
		var liveGallery []string
		_ = json.Unmarshal([]byte(strings.TrimSpace(cand.imageURLsJSON)), &liveGallery)
		origTitle := strings.TrimSpace(cand.title)
		origDesc := strings.TrimSpace(cand.description)
		detailRes := opts.GetDetailFn(ctx, cookie, cand.itemID, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(store, cand.accountID),
		})
		if detailRes != nil && detailRes.Success && detailRes.Item != nil {
			liveGallery = mergeUniqueURLs(detailRes.Item.ImageURLs, liveGallery, maxXianyuImages)
			if origTitle == "" && strings.TrimSpace(detailRes.Item.Title) != "" {
				origTitle = strings.TrimSpace(detailRes.Item.Title)
			}
			if strings.TrimSpace(detailRes.Item.Description) != "" && origDesc == "" {
				origDesc = strings.TrimSpace(detailRes.Item.Description)
			}
		}
		if origTitle == "" {
			continue
		}
		if origDesc == "" {
			origDesc = origTitle
		}

		pb := pickBestPlaybook(playbooks, expType)
		faqGuide := loadProductFAQGuide(ctx, store, cand.productID)

		newTitle, newDesc, copyErr := generateOptimizedCopy(ctx, opts.AIConfig, pb, expType, origTitle, origDesc, faqGuide, base)
		if copyErr != nil {
			slog.Warn("growth copy generation failed", "item_id", cand.itemID, "error", copyErr)
			continue
		}

		newTitle = truncateRunes(SanitizeListingText(newTitle), 30)
		newDesc = SanitizeListingText(newDesc)
		scanRes, sErr := opts.ComplianceScanFn(ctx, newTitle, newDesc)
		if sErr != nil {
			scanRes = compliance.ScanContent(newTitle, newDesc)
		}
		if scanRes.Verdict == compliance.VerdictWarn {
			newTitle = truncateRunes(SanitizeListingText(scanRes.SanitizedTitle), 30)
			newDesc = SanitizeListingText(scanRes.SanitizedDescription)
			scanRes, sErr = opts.ComplianceScanFn(ctx, newTitle, newDesc)
			if sErr != nil {
				scanRes = compliance.ScanContent(newTitle, newDesc)
			}
		}
		if !scanRes.Passed || scanRes.Verdict == compliance.VerdictBlock || newTitle == "" || newDesc == "" {
			continue
		}

		var prodPtr *int64
		if cand.productID.Valid && cand.productID.Int64 > 0 {
			v := cand.productID.Int64
			prodPtr = &v
		}

		var ocrCfg compliance.ImageOCRConfig
		if opts.ImageOCRConfig != nil {
			ocrCfg = *opts.ImageOCRConfig
		} else {
			ocrCfg = compliance.LoadImageOCRConfig(ctx, store, toComplianceFallbackAI(opts.AIConfig))
		}

		mergedImgPaths, imgSource, _ := selectCandidateImagesForItemWithOCR(
			ctx, store, prodPtr, cand.itemID, liveGallery, newTitle,
			opts.StaticRoot, opts.ImageGenConfig, opts.LoadImageFn, opts.GenerateImageFn, &ocrCfg,
		)

		snap := growthBeforeSnapshot{
			AccountID:    cand.accountID,
			ItemID:       cand.itemID,
			ProductID:    prodPtr,
			Title:        origTitle,
			Description:  origDesc,
			PriceCNY:     cand.priceCNY,
			ImageURLs:    liveGallery,
			ImageAltered: false,
			Baseline7d:   base,
		}
		snapJSON, _ := json.Marshal(snap)

		nowStr := db.FormatUTCTime(nowUTC)
		targetRef := fmt.Sprintf("%d:%s", cand.accountID, cand.itemID)
		hypothesis := fmt.Sprintf("应用策略「%s」优化%s，预计7日内提升曝光与想要转化", pb.Title, expTypeLabel(expType))
		successMetric := "7日日均曝光/浏览提升>=15%（或想要率提升>=0.5个百分点）"
		killCondition := "连续>=2个完整日日均曝光或浏览跌破基线50%"

		meta := experimentResultMeta{
			PlaybookID:    pb.ID,
			PlaybookTitle: pb.Title,
			ImageSource:   imgSource,
			NewTitle:      newTitle,
		}
		metaJSON, _ := json.Marshal(meta)

		insRes, insErr := store.DB.ExecContext(ctx, `
			INSERT INTO growth_experiments (
				channel, experiment_type, hypothesis, target_ref, budget_bucket, budget_cap_cny,
				before_snapshot_json, success_metric, kill_condition, status, result_json, created_at, updated_at
			) VALUES ('xianyu', ?, ?, ?, '', 0, ?, ?, ?, 'proposed', ?, ?, ?)
		`, expType, hypothesis, targetRef, string(snapJSON), successMetric, killCondition, string(metaJSON), nowStr, nowStr)
		if insErr != nil {
			return fmt.Errorf("insert proposed growth_experiment: %w", insErr)
		}
		expID, _ := insRes.LastInsertId()

		imageAltered := false
		if len(mergedImgPaths) > 0 {
			if len(liveGallery) > 0 {
				backupPaths, bErr := BackupItemImagesLocally(ctx, expID, liveGallery, opts.StaticRoot, opts.LoadImageFn)
				if bErr != nil || len(backupPaths) == 0 {
					// Fail-safe fallback: drop image changes and run copy-only rather than risking un-rollbackable gallery replacement.
					slog.Warn("backup listing images failed, falling back to copy-only experiment", "exp_id", expID, "item_id", cand.itemID, "error", bErr)
					mergedImgPaths = nil
					imgSource = ""
				} else {
					snap.ImageAltered = true
					snap.BackupImagePaths = backupPaths
					imageAltered = true
				}
			} else {
				snap.ImageAltered = true
				imageAltered = true
			}
			if imageAltered {
				updatedSnapJSON, _ := json.Marshal(snap)
				if _, uErr := store.DB.ExecContext(ctx, `UPDATE growth_experiments SET before_snapshot_json = ?, updated_at = ? WHERE id = ?`, string(updatedSnapJSON), nowStr, expID); uErr != nil {
					cleanupGrowthBackupPaths(opts.StaticRoot, snap.BackupImagePaths)
					abortGrowthProposal(ctx, store, expID, &meta, "更新实验前快照失败: "+uErr.Error(), nowStr)
					return fmt.Errorf("update growth_experiment %d snapshot: %w", expID, uErr)
				}
			}
		}

		meta.ImageAltered = imageAltered
		meta.ImageSource = imgSource
		metaJSON, _ = json.Marshal(meta)

		if opts.RiskGuard != nil {
			if rlErr := opts.RiskGuard.EnforceAccountRateLimit(ctx, cand.accountID, 0); rlErr != nil {
				cleanupGrowthBackupPaths(opts.StaticRoot, snap.BackupImagePaths)
				abortGrowthProposal(ctx, store, expID, &meta, "触发风控限流: "+rlErr.Error(), nowStr)
				if rep.Evaluated == 0 && rep.Started == 0 && rep.SkippedReason == "" {
					rep.SkippedReason = "risk_rate_limit"
				}
				return nil
			}
		}

		editParams := &xianyu.ItemEditParams{
			Title:       &newTitle,
			Description: &newDesc,
			StaticRoot:  opts.StaticRoot,
		}
		if imageAltered && len(mergedImgPaths) > 0 {
			editParams.ImagePaths = mergedImgPaths
		}

		editRes := opts.EditItemFn(ctx, cookie, cand.itemID, editParams, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(store, cand.accountID),
		})
		if editRes == nil || !editRes.Success {
			errMsg := "EditOnlineItem 提交失败"
			if editRes != nil && strings.TrimSpace(editRes.Message) != "" {
				errMsg = strings.TrimSpace(editRes.Message)
			}
			if opts.RiskGuard != nil && editRes != nil {
				opts.RiskGuard.InspectPlatformResultForRisk(ctx, store, cand.accountID, map[string]any{
					"success": false,
					"message": errMsg,
					"raw":     editRes.Raw,
				})
			}
			cleanupGrowthBackupPaths(opts.StaticRoot, snap.BackupImagePaths)
			abortGrowthProposal(ctx, store, expID, &meta, errMsg, nowStr)
			if IsRiskError(errMsg) {
				if rep.Evaluated == 0 && rep.Started == 0 && rep.SkippedReason == "" {
					rep.SkippedReason = "risk_blocked"
				}
				return nil
			}
			continue
		}

		// Persist post-EditItemFn DB state using WithoutCancel so caller ctx cancellation
		// cannot leave Xianyu and SQLite out of sync.
		persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		evalAtStr := db.FormatUTCTime(nowUTC.Add(growthEvalDuration))
		if imageAltered {
			finalImgs := mergedImgPaths
			if len(editRes.UploadedImageURLs) > 0 {
				finalImgs = editRes.UploadedImageURLs
			}
			imgJSON, _ := json.Marshal(finalImgs)
			if _, uErr := store.DB.ExecContext(persistCtx, `
				UPDATE platform_items
				SET title = ?, description = ?, image_urls_json = ?, last_core_edit_at = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ?
			`, newTitle, newDesc, string(imgJSON), nowStr, nowStr, cand.accountID, cand.itemID); uErr != nil {
				slog.Warn("update platform_items after growth edit failed", "item_id", cand.itemID, "error", uErr)
			}
		} else {
			if _, uErr := store.DB.ExecContext(persistCtx, `
				UPDATE platform_items
				SET title = ?, description = ?, last_core_edit_at = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ?
			`, newTitle, newDesc, nowStr, nowStr, cand.accountID, cand.itemID); uErr != nil {
				slog.Warn("update platform_items after growth copy edit failed", "item_id", cand.itemID, "error", uErr)
			}
		}

		if _, uErr := store.DB.ExecContext(persistCtx, `
			UPDATE growth_experiments
			SET status = 'running', start_at = ?, eval_at = ?, result_json = ?, updated_at = ?
			WHERE id = ?
		`, nowStr, evalAtStr, string(metaJSON), nowStr, expID); uErr != nil {
			cancelPersist()
			return fmt.Errorf("mark growth_experiment %d running: %w", expID, uErr)
		}

		if logErr := store.LogAudit(persistCtx, "autopilot", "growth.experiment_started", fmt.Sprintf(
			"exp=%d item=%s type=%s playbook=%d image_altered=%v image_source=%s",
			expID, cand.itemID, expType, pb.ID, imageAltered, imgSource,
		)); logErr != nil {
			slog.Warn("log growth.experiment_started failed", "exp_id", expID, "error", logErr)
		}
		cancelPersist()
		if opts.NotifySvc != nil {
			nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			opts.NotifySvc.Send(nCtx, "publish_result", "已启动商品优化实验",
				fmt.Sprintf("实验 `#%d`（商品 `%s`）已应用策略「%s」：新标题 **%s**（图片改动：%v），7日后自动评估效果。",
					expID, cand.itemID, pb.Title, newTitle, imageAltered), false)
			cancel()
		}

		rep.Started++
		rep.PlaybooksUsed++
	}

	return nil
}

func computeBaseline7d(
	ctx context.Context,
	store *db.Store,
	accountID int64,
	itemID, todayCST string,
	nowUTC time.Time,
	itemExpo, itemView, itemWant, daysOnline int,
) baselineMetrics {
	cutoffDate := nowUTC.In(cstZone).AddDate(0, 0, -7).Format("2006-01-02")
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT COALESCE(delta_exposure, 0), COALESCE(delta_view, 0), COALESCE(delta_want, 0)
		FROM item_daily_metrics
		WHERE account_id = ? AND item_id = ? AND metric_date >= ? AND metric_date <= ?
		ORDER BY metric_date DESC
		LIMIT 7
	`, accountID, itemID, cutoffDate, todayCST)

	var days, sumExpo, sumView, sumWant int
	if err == nil {
		for rows.Next() {
			var de, dv, dw int
			if rows.Scan(&de, &dv, &dw) == nil {
				days++
				sumExpo += de
				sumView += dv
				sumWant += dw
			}
		}
		_ = rows.Close()
	}

	// Fallback to cumulative platform_items counts ONLY when zero item_daily_metrics rows exist.
	if days == 0 {
		effDays := daysOnline
		if effDays <= 0 {
			effDays = 7
		}
		if effDays > 7 {
			effDays = 7
		}
		sumExpo = itemExpo
		sumView = itemView
		sumWant = itemWant
		days = effDays
	}

	avgExpo := round2(float64(sumExpo) / float64(max(days, 1)))
	avgView := round2(float64(sumView) / float64(max(days, 1)))
	wantRate := 0.0
	if sumView > 0 {
		wantRate = round2(float64(sumWant) / float64(sumView) * 100.0)
	}
	orders7d := countItemOrdersSince(ctx, store, accountID, itemID, nowUTC.Add(-7*24*time.Hour))

	return baselineMetrics{
		Days:             days,
		TotalExposure:    sumExpo,
		TotalViews:       sumView,
		TotalWants:       sumWant,
		TotalOrders:      orders7d,
		AvgDailyExposure: avgExpo,
		AvgDailyView:     avgView,
		WantRate:         wantRate,
	}
}

func classifyCandidateExperiment(base baselineMetrics, daysOnline int) string {
	if daysOnline >= 5 && base.TotalViews < 10 {
		return "low_exposure"
	}
	if base.TotalViews >= 50 && base.WantRate < 1.0 {
		return "low_conversion"
	}
	return ""
}

func pickBestPlaybook(playbooks []db.OptimizationPlaybook, expType string) db.OptimizationPlaybook {
	wantPattern := "copy_seo"
	if expType == "low_conversion" {
		wantPattern = "copy_conversion"
	}
	best := playbooks[0]
	for _, pb := range playbooks {
		if pb.PatternType == wantPattern {
			return pb
		}
	}
	return best
}

func generateOptimizedCopy(
	ctx context.Context,
	aiCfg xianyu.AIConfig,
	pb db.OptimizationPlaybook,
	expType, origTitle, origDesc, faqGuide string,
	base baselineMetrics,
) (string, string, error) {
	if aiCfg.IsConfigured() || aiCfg.HTTPClient != nil {
		sysPrompt := "你是闲鱼资深电商运营专家，负责根据真实商品数据优化闲鱼商品标题和详情。\n" +
			"硬性规则：\n" +
			"1. 标题控制在 30 个汉字以内，高转化搜索词放前 12 字。\n" +
			"2. 严禁虚构官方授权、虚假销量或商品实际不具备的功能。\n" +
			"3. 严禁出现网址/URL/微信/VX/QQ/手机号/VPN/代理/破解/盗版等红线词。\n" +
			`4. 仅输出合法 JSON：{"title":"优化后标题","description":"优化后详情"}`

		userPrompt := fmt.Sprintf(
			"优化目标：%s\n采用策略：%s（%s）\n近7日数据：日均曝光 %.1f，总浏览 %d，想要率 %.2f%%\n原标题：%s\n原详情：\n%s\n",
			expTypeLabel(expType), pb.Title, pb.RuleJSON,
			base.AvgDailyExposure, base.TotalViews, base.WantRate,
			truncateRunes(SanitizeListingText(origTitle), 40),
			truncateRunes(SanitizeListingText(origDesc), 1200),
		)
		if fg := strings.TrimSpace(SanitizeListingText(faqGuide)); fg != "" {
			userPrompt += "\n商品补充使用说明/FAQ：\n" + truncateRunes(fg, 600)
		}

		raw, err := xianyu.CallChatCompletion(ctx, aiCfg, []xianyu.LLMChatMessage{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: userPrompt},
		}, 0.4, 1200, true)
		if err == nil {
			var parsed struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			}
			if jErr := json.Unmarshal([]byte(stripJSONFences(raw)), &parsed); jErr == nil {
				t := strings.TrimSpace(parsed.Title)
				d := strings.TrimSpace(parsed.Description)
				if t != "" && d != "" {
					return t, d, nil
				}
			}
		} else {
			slog.Warn("growth AI copy optimization failed, using deterministic playbook fallback", "error", err)
		}
	}

	// Deterministic playbook rewrite fallback when AI is unconfigured or unavailable.
	cleanTitle := SanitizeListingText(origTitle)
	cleanDesc := SanitizeListingText(origDesc)
	var newTitle string
	for _, cand := range CandidateTitleVariants(cleanTitle) {
		if strings.TrimSpace(cand) != "" && strings.TrimSpace(cand) != strings.TrimSpace(cleanTitle) {
			newTitle = cand
			break
		}
	}
	if newTitle == "" {
		newTitle = truncateRunes("【现货直发】"+cleanTitle, 30)
	}

	var descBuilder strings.Builder
	descBuilder.WriteString(cleanDesc)
	if !strings.Contains(cleanDesc, "【发货与交付】") {
		descBuilder.WriteString("\n\n【发货与交付】拍下后站内消息及时交付，在线指引快速上手。")
	}
	if !strings.Contains(cleanDesc, "【售后保障】") {
		descBuilder.WriteString("\n【售后保障】商品真实可用，遇到使用问题请第一时间站内私信联系处理。")
	}
	if fg := strings.TrimSpace(SanitizeListingText(faqGuide)); fg != "" && !strings.Contains(cleanDesc, fg) {
		descBuilder.WriteString("\n【常见问题】")
		descBuilder.WriteString(truncateRunes(fg, 400))
	}
	return newTitle, strings.TrimSpace(descBuilder.String()), nil
}

func loadProductFAQGuide(ctx context.Context, store *db.Store, productID sql.NullInt64) string {
	if store == nil || store.Reader() == nil || !productID.Valid || productID.Int64 <= 0 {
		return ""
	}
	var faq string
	_ = store.Reader().QueryRowContext(ctx, `SELECT COALESCE(faq_guide, '') FROM products WHERE id = ?`, productID.Int64).Scan(&faq)
	return strings.TrimSpace(faq)
}

func loadGrowthDailyEditCap(ctx context.Context, store *db.Store) int {
	capVal := defaultGrowthDailyEditCap
	if raw, found, err := store.GetSetting(ctx, "growth_daily_edit_cap", ""); err == nil && found {
		var n int
		if _, sErr := fmt.Sscanf(strings.TrimSpace(raw), "%d", &n); sErr == nil && n >= 1 && n <= 20 {
			capVal = n
		}
	}
	return capVal
}

func loadGrowthCooldownDays(ctx context.Context, store *db.Store) int {
	days := defaultCoreEditCooldown
	if raw, found, err := store.GetSetting(ctx, "core_edit_cooldown_days", ""); err == nil && found {
		var n int
		if _, sErr := fmt.Sscanf(strings.TrimSpace(raw), "%d", &n); sErr == nil && n >= defaultCoreEditCooldown && n <= 30 {
			days = n
		}
	}
	return days
}

func countGrowthStartedSince(ctx context.Context, store *db.Store, sinceUTC time.Time) (int, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM growth_experiments
		WHERE channel = 'xianyu'
		  AND status IN ('running', 'won', 'rolled_back', 'rollback_failed')
		  AND start_at IS NOT NULL AND start_at >= ?
	`, db.FormatUTCTime(sinceUTC)).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("count daily growth experiments: %w", err)
	}
	return cnt, nil
}

func countItemOrdersSince(ctx context.Context, store *db.Store, accountID int64, itemID string, sinceUTC time.Time) int {
	var cnt int
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM orders
		WHERE account_id = ? AND item_id = ?
		  AND is_history = 0
		  AND LOWER(COALESCE(status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(paid_at, order_created_at, created_at) >= ?
	`, accountID, itemID, db.FormatUTCTime(sinceUTC)).Scan(&cnt)
	return cnt
}

func loadAccountCookieForGrowth(ctx context.Context, store *db.Store, accountID int64) (string, string, bool, error) {
	var rawCookie, keepalive string
	var enabled int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(cookie, ''), COALESCE(keepalive_status, ''), enabled
		FROM accounts WHERE id = ?
	`, accountID).Scan(&rawCookie, &keepalive, &enabled); err != nil {
		return "", "", false, err
	}
	cookie, decErr := store.OpenCookie(rawCookie)
	if decErr != nil {
		return "", keepalive, enabled != 0, decErr
	}
	return cookie, keepalive, enabled != 0, nil
}

func parseTargetRef(ref string) (int64, string) {
	parts := strings.SplitN(strings.TrimSpace(ref), ":", 2)
	if len(parts) != 2 {
		return 0, ""
	}
	var accID int64
	_, _ = fmt.Sscanf(parts[0], "%d", &accID)
	return accID, strings.TrimSpace(parts[1])
}

func mergeUniqueURLs(primary, secondary []string, maxCount int) []string {
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	out := make([]string, 0, min(maxCount, len(primary)+len(secondary)))
	add := func(list []string) {
		for _, u := range list {
			if len(out) >= maxCount {
				return
			}
			t := strings.TrimSpace(u)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	add(primary)
	add(secondary)
	return out
}

func isTerminalItemMissingError(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	for _, tok := range []string{"不存在", "已删除", "已下架", "not found", "deleted", "item_not_exist"} {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func expTypeLabel(expType string) string {
	switch strings.ToLower(strings.TrimSpace(expType)) {
	case "low_exposure":
		return "低曝光商品"
	case "low_conversion":
		return "低转化商品"
	default:
		return "在售商品"
	}
}

func cleanupGrowthBackupPaths(staticRoot string, backupPaths []string) {
	for _, p := range backupPaths {
		if full, ok := resolveSafeLocalAsset(staticRoot, p); ok {
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("cleanup growth backup file failed", "path", full, "error", err)
			}
		}
	}
}

func abortGrowthProposal(ctx context.Context, store *db.Store, expID int64, meta *experimentResultMeta, reason, nowStr string) {
	if store == nil || store.DB == nil || expID <= 0 {
		return
	}
	if meta != nil {
		meta.Outcome = "aborted"
		meta.Reason = reason
	}
	abortedJSON, _ := json.Marshal(meta)
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := store.DB.ExecContext(persistCtx, `
		UPDATE growth_experiments SET status = 'aborted', ended_at = ?, result_json = ?, updated_at = ? WHERE id = ?
	`, nowStr, string(abortedJSON), nowStr, expID); err != nil {
		slog.Warn("mark growth proposal aborted failed", "exp_id", expID, "error", err)
	}
}
