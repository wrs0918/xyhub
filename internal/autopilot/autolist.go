package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	autolistWindowStartMin = 8*60 + 30  // 08:30 CST
	autolistWindowEndMin   = 22*60 + 30 // 22:30 CST
	minAccountSpacing      = 60 * time.Minute
	maxJitterExtra         = 30 * time.Minute
	maxAutolistImageBytes  = 8 * 1024 * 1024
)

var (
	cstZone         = time.FixedZone("CST", 8*3600)
	riskSignals     = []string{"RGV587", "USER_VALIDATE", "FAIL_SYS_USER_VALIDATE", "滑块", "风控"}
	violationTokens = []string{"违规", "违禁", "扣分", "禁售", "屏蔽", "审核不通过", "发布被拒", "拒绝发布", "涉嫌", "下架处理", "限制发布"}
)

// IsRiskError detects account risk / RGV587 / captcha signals from platform messages.
func IsRiskError(msg string) bool {
	upper := strings.ToUpper(strings.TrimSpace(msg))
	if upper == "" {
		return false
	}
	for _, tok := range riskSignals {
		if strings.Contains(upper, strings.ToUpper(tok)) {
			return true
		}
	}
	return false
}

// IsViolationError detects listing violation / rejection / penalty signals.
func IsViolationError(msg string) bool {
	s := strings.TrimSpace(msg)
	if s == "" {
		return false
	}
	for _, tok := range violationTokens {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

// PublishFunc abstracts Xianyu PublishItem for unit testing.
type PublishFunc func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult

// ImageLoaderFunc loads image bytes and suggested file extension for a candidate URL/path.
type ImageLoaderFunc func(ctx context.Context, rawURL string) ([]byte, string, error)

// ProbeSearchFunc checks whether a newly published listing title is visible (not shadow-banned).
// Returning blocked=true triggers automatic category blacklisting.
type ProbeSearchFunc func(ctx context.Context, accountID int64, cookie, keyword string) (blocked bool, reason string, err error)

// AutolistTickOptions configures one scheduled or manual autolist tick.
type AutolistTickOptions struct {
	DefaultAutomationEnabled bool
	NowFn                    func() time.Time
	JitterFn                 func(max time.Duration) time.Duration
	RiskGuard                *xianyu.RiskGuard
	NotifySvc                *notify.Service
	AIConfig                 xianyu.AIConfig
	ImageOCRConfig           *compliance.ImageOCRConfig
	ImageGenConfig           *ImageGenConfig
	StaticRoot               string
	PublishFn                PublishFunc
	LoadImageFn              ImageLoaderFunc
	ExistingImageHashesFn    func(ctx context.Context, accountID int64) ([]uint64, error)
	ProbeSearchFn            ProbeSearchFunc
	ComplianceScanFn         ComplianceScanner
	EnsurePresetFn           func(ctx context.Context, store *db.Store, in PresetTemplateInput) (int64, bool, error)
	GenerateCopyFn           CopyGeneratorFunc
	GenerateImageFn          ImageGenerateFunc
	LinkExtractOpts          LinkExtractOptions
}

// AutolistTickReport captures the observable outcome of one RunAutolistTick call.
type AutolistTickReport struct {
	SkippedReason string   `json:"skipped_reason,omitempty"`
	Paused        bool     `json:"paused"`
	Published     int      `json:"published"`
	Probation     int      `json:"probation"`
	Rejected      int      `json:"rejected"`
	Blacklisted   int      `json:"blacklisted"`
	ListedItemIDs []string `json:"listed_item_ids,omitempty"`
}

type autolistAccount struct {
	id            int64
	cookie        string
	sellerType    string
	keepaliveStat string
}

type opportunityRow struct {
	id                 int64
	supplierID         int64
	upstreamSKU        string
	supplierParamsJSON string
	productID          sql.NullInt64
	title              string
	description        string
	imageURL           string
	imageFailCount     int
	imageFailReason    string
	imageNextRetryAt   sql.NullString
	categoryKey        string
	categoryRisk       string
	costCNY            float64
	suggestedPriceCNY  float64
	complianceStatus   string
	score              float64
}

// PauseAutolist disables `autolist_enabled`, records reason in settings & audit_logs,
// and sends an alert via notifySvc without affecting order sync, AI CS, or fulfillment.
func PauseAutolist(ctx context.Context, store *db.Store, notifySvc *notify.Service, reason string) error {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "检测到账号风控或保活异常"
	}
	if err := store.SetSetting(ctx, "autolist_enabled", "false"); err != nil {
		return fmt.Errorf("disable autolist_enabled: %w", err)
	}
	if err := store.SetSetting(ctx, "autolist_paused_reason", cleanReason); err != nil {
		slog.Warn("save autolist_paused_reason failed", "error", err)
	}
	if err := store.LogAudit(ctx, "autopilot", "autolist.risk_pause", cleanReason); err != nil {
		slog.Warn("log autolist.risk_pause audit failed", "error", err)
	}
	if notifySvc != nil {
		nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		notifySvc.Send(nCtx, "account_risk", "自动扩品已自动暂停",
			fmt.Sprintf("检测到异常：**%s**。\n已自动关闭 `autolist_enabled` 暂停扩品。\n订单同步、AI 客服与自动发货**不受影响**。", cleanReason), false)
		cancel()
	}
	return nil
}

// BlacklistCategory adds categoryKey to `category_blacklist`, marks candidate/rejected/probation
// entries of that category as `blacklisted`, writes audit_logs, and sends a WeCom alert.
func BlacklistCategory(ctx context.Context, store *db.Store, notifySvc *notify.Service, categoryKey string, triggerOppID int64, reason string) error {
	catKey := normalizeCategoryKey(categoryKey)
	if catKey == "" {
		return fmt.Errorf("category_key is empty")
	}
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "触发平台违规/屏蔽信号"
	}
	nowStr := db.FormatUTCTime(db.NowUTC())

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin blacklist tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO category_blacklist (category_key, reason, created_at)
		VALUES (?, ?, ?)
		ON CONFLICT(category_key) DO UPDATE SET
			reason = excluded.reason
	`, catKey, cleanReason, nowStr); err != nil {
		return fmt.Errorf("upsert category_blacklist %s: %w", catKey, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE opportunity_pool
		SET status = 'blacklisted',
		    reject_reason = ?,
		    violation_reason = ?,
		    updated_at = ?
		WHERE category_key = ?
		  AND status IN ('candidate', 'rejected', 'probation')
	`, "品类已自动拉黑："+cleanReason, cleanReason, nowStr, catKey); err != nil {
		return fmt.Errorf("blacklist opportunity_pool category %s: %w", catKey, err)
	}
	if triggerOppID > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = 'blacklisted',
			    reject_reason = ?,
			    violation_reason = ?,
			    updated_at = ?
			WHERE id = ?
		`, "触发违规自动拉黑："+cleanReason, cleanReason, nowStr, triggerOppID); err != nil {
			return fmt.Errorf("blacklist trigger opp %d: %w", triggerOppID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit blacklist tx: %w", err)
	}

	if logErr := store.LogAudit(ctx, "autopilot", "autolist.category_blacklist", fmt.Sprintf("category=%s opp_id=%d reason=%s", catKey, triggerOppID, cleanReason)); logErr != nil {
		slog.Warn("log category_blacklist audit failed", "category_key", catKey, "error", logErr)
	}
	if notifySvc != nil {
		nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		notifySvc.Send(nCtx, "account_risk", "自动扩品已拉黑风险品类",
			fmt.Sprintf("品类 `%s` 检测到违规或屏蔽信号（%s），已自动写入 `category_blacklist` 并停止该品类扩品。", catKey, cleanReason), false)
		cancel()
	}
	return nil
}

// RunAutolistTick enforces every Phase A safety gate and publishes at most 1 eligible SKU per tick
// (respecting daily cap, online cap, CST active window, per-account 1h+ jitter spacing, compliance,
// title/image dedup, category probation, and automatic blacklisting / risk pause).
func RunAutolistTick(ctx context.Context, store *db.Store, opts AutolistTickOptions) (*AutolistTickReport, error) {
	rep := &AutolistTickReport{}
	if store == nil || store.DB == nil {
		return rep, fmt.Errorf("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return rep, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	// 1. Master switch isolation: requires automation_enabled=true AND autolist_enabled=true.
	// Deliberately independent of growth_autopilot_enabled.
	autoEnabled, aErr := store.IsAutomationEnabled(ctx, opts.DefaultAutomationEnabled)
	if aErr != nil {
		return rep, fmt.Errorf("read automation_enabled: %w", aErr)
	}
	if !autoEnabled {
		rep.SkippedReason = "automation_disabled"
		return rep, nil
	}
	cfg, cErr := store.GetAutolistConfig(ctx)
	if cErr != nil {
		return rep, fmt.Errorf("read autolist config: %w", cErr)
	}
	if !cfg.Enabled {
		rep.SkippedReason = "autolist_disabled"
		return rep, nil
	}

	nowUTC := db.NowUTC()
	if opts.NowFn != nil {
		nowUTC = opts.NowFn().UTC()
	}
	nowCST := nowUTC.In(cstZone)
	curMin := nowCST.Hour()*60 + nowCST.Minute()
	// 2. Active CST window: 08:30–22:30.
	if curMin < autolistWindowStartMin || curMin > autolistWindowEndMin {
		rep.SkippedReason = "outside_window"
		return rep, nil
	}

	// 3. Enforce online item cap and daily CST cap.
	onlineCount, err := countOnlineItems(ctx, store)
	if err != nil {
		return rep, err
	}
	if onlineCount >= cfg.OnlineCap {
		rep.SkippedReason = "online_cap_reached"
		return rep, nil
	}
	dayStartUTC := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, cstZone).UTC()
	listedToday, err := countListedSince(ctx, store, dayStartUTC)
	if err != nil {
		return rep, err
	}
	if listedToday >= cfg.DailyCap {
		rep.SkippedReason = "daily_cap_reached"
		return rep, nil
	}

	// 4. Load active Xianyu accounts and check keepalive / RGV587 / polish_risk_paused signals.
	accts, err := loadAutolistAccounts(ctx, store)
	if err != nil {
		return rep, err
	}
	if len(accts) == 0 {
		rep.SkippedReason = "no_account"
		return rep, nil
	}

	var target *autolistAccount
	for i := range accts {
		a := &accts[i]
		if a.keepaliveStat == "risk_blocked" || a.keepaliveStat == "expired" {
			reason := fmt.Sprintf("账号 #%d 保活状态异常（%s）", a.id, a.keepaliveStat)
			_ = PauseAutolist(ctx, store, opts.NotifySvc, reason)
			rep.Paused = true
			rep.SkippedReason = "account_risk_paused"
			return rep, nil
		}
		if opts.RiskGuard != nil {
			if open, _ := opts.RiskGuard.IsCircuitOpen(a.id); open {
				reason := fmt.Sprintf("账号 #%d 触发风控熔断（RGV587）", a.id)
				_ = PauseAutolist(ctx, store, opts.NotifySvc, reason)
				rep.Paused = true
				rep.SkippedReason = "risk_circuit_open"
				return rep, nil
			}
		}
		if paused, pReason := isPolishRiskPaused(ctx, store, a.id, nowUTC); paused {
			reason := fmt.Sprintf("账号 #%d 擦亮风控自停生效中（%s）", a.id, pReason)
			_ = PauseAutolist(ctx, store, opts.NotifySvc, reason)
			rep.Paused = true
			rep.SkippedReason = "polish_risk_paused"
			return rep, nil
		}
		if strings.TrimSpace(a.cookie) == "" {
			continue
		}
		// Per-account >= 1 hour + random jitter spacing.
		ready, sErr := isAccountAutolistReady(ctx, store, a.id, nowUTC)
		if sErr != nil {
			return rep, sErr
		}
		if ready {
			target = a
			break
		}
	}
	if target == nil {
		rep.SkippedReason = "account_cooldown"
		return rep, nil
	}

	// 5. Load blacklist + existing titles/hashes + candidates (all rows closed immediately).
	blacklistedCats, err := loadCategoryBlacklist(ctx, store)
	if err != nil {
		return rep, err
	}
	candidates, err := loadCandidateOpportunities(ctx, store)
	if err != nil {
		return rep, err
	}
	if len(candidates) == 0 {
		rep.SkippedReason = "no_candidates"
		return rep, nil
	}

	existingTitles, existingLocalImages, err := loadAccountOnlineTitlesAndImages(ctx, store, target.id)
	if err != nil {
		return rep, err
	}
	var existingHashes []uint64
	if opts.ExistingImageHashesFn != nil {
		hList, hErr := opts.ExistingImageHashesFn(ctx, target.id)
		if hErr != nil {
			return rep, fmt.Errorf("load existing image hashes: %w", hErr)
		}
		existingHashes = hList
	} else {
		existingHashes = computeLocalImageHashes(existingLocalImages, opts.StaticRoot)
	}

	pubFn := opts.PublishFn
	if pubFn == nil {
		pubFn = xianyu.PublishItem
	}
	imgLoader := opts.LoadImageFn
	if imgLoader == nil {
		imgLoader = defaultLoadImageBytes
	}
	scanFn := opts.ComplianceScanFn
	if scanFn == nil {
		scanFn = func(c context.Context, title, desc string) (compliance.ScanResult, error) {
			return compliance.ScanContentWithStore(c, store, title, desc)
		}
	}

	var ocrCfg compliance.ImageOCRConfig
	if opts.ImageOCRConfig != nil {
		ocrCfg = *opts.ImageOCRConfig
	} else {
		ocrCfg = compliance.LoadImageOCRConfig(ctx, store, toComplianceFallbackAI(opts.AIConfig))
	}
	var imgGenCfg ImageGenConfig
	if opts.ImageGenConfig != nil {
		imgGenCfg = *opts.ImageGenConfig
	} else {
		imgGenCfg = LoadImageGenConfig(ctx, store, opts.AIConfig)
	}
	aiImgFallbackEnabled := isAutolistAIImageFallbackEnabled(ctx, store)

candidateLoop:
	for _, opp := range candidates {
		if ctx.Err() != nil {
			break
		}
		// Re-check live category blacklist.
		if blacklistedCats[opp.categoryKey] {
			nowStr := db.FormatUTCTime(nowUTC)
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'blacklisted', reject_reason = '品类已拉黑', updated_at = ? WHERE id = ?
			`, nowStr, opp.id)
			rep.Blacklisted++
			continue
		}
		// Skip if already bound to an online item.
		if opp.productID.Valid && opp.productID.Int64 > 0 {
			alreadyOnline, oErr := hasOnlineItemForProduct(ctx, store, opp.productID.Int64)
			if oErr != nil {
				return rep, oErr
			}
			if alreadyOnline {
				continue
			}
		}

		// Category probation gate for account / edu / unknown risk tiers.
		requiresProbation := opp.categoryRisk == CategoryRiskAccount || opp.categoryRisk == CategoryRiskEdu || opp.categoryRisk == CategoryRiskUnknown
		if requiresProbation {
			allowed, pErr := checkCategoryProbationAllowed(ctx, store, opp.categoryKey, blacklistedCats)
			if pErr != nil {
				return rep, pErr
			}
			if !allowed {
				continue
			}
		}

		// Generate listing copy (AI if configured, else deterministic SEO + FAQ template).
		// Strip external URLs, emails, and QQ/WeChat/phone contacts before final compliance gate.
		rawTitleCheck, rawDescCheck := opp.title, opp.description
		rawScan, rawScanErr := scanFn(ctx, rawTitleCheck, rawDescCheck)
		if rawScanErr != nil {
			rawScan = compliance.ScanContent(rawTitleCheck, rawDescCheck)
		}
		if !rawScan.Passed || rawScan.Verdict == compliance.VerdictBlock {
			reason := "合规闸门拦截：命中红线或站外引流词"
			if len(rawScan.Hits) > 0 && rawScan.Hits[0].Term != "" {
				reason = fmt.Sprintf("合规闸门拦截：命中违禁词「%s」", rawScan.Hits[0].Term)
			}
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'rejected', compliance_status = 'block', score = 0, reject_reason = ?, updated_at = ? WHERE id = ?
			`, reason, db.FormatUTCTime(nowUTC), opp.id)
			rep.Rejected++
			continue
		}

		// 1) Load reusable is_preset=1 template assets (Chinese copy + ALL local images up to 9).
		var presetAssets *PresetAssets
		if opp.productID.Valid && opp.productID.Int64 > 0 {
			presetAssets = loadLocalPresetAssetsForProduct(ctx, store, opp.productID.Int64, opts.StaticRoot)
		}

		// 2) Copy selection:
		//    - If an existing preset template has non-empty Chinese title & description, reuse it directly!
		//    - Otherwise extract external links -> text, load up to 2 Chinese presets as style refs, and
		//      generate natural Chinese copy via AI. NEVER fall back to English splicing!
		var (
			title        string
			desc         string
			extraLinkCtx string
		)
		usedPresetCopy := false
		if presetAssets != nil && strings.TrimSpace(presetAssets.Title) != "" && strings.TrimSpace(presetAssets.Description) != "" {
			tClean := truncateRunes(SanitizeListingText(presetAssets.Title), 30)
			dClean := SanitizeListingText(presetAssets.Description)
			if tClean != "" && dClean != "" && !HasExcessiveUntranslatedEnglish(tClean, dClean) {
				title = tClean
				desc = dClean
				usedPresetCopy = true
			}
		}

		if !usedPresetCopy {
			linkOpts := opts.LinkExtractOpts
			if linkOpts.ProxyURL == "" {
				linkOpts.ProxyURL = opts.AIConfig.ProxyURL
			}
			var linkWarnings []string
			extraLinkCtx, linkWarnings = ExtractExternalLinksContext(ctx, opp.description, linkOpts)
			for _, w := range linkWarnings {
				slog.Info("autolist link extraction note", "opp_id", opp.id, "warning", w)
			}

			styleRefs := loadStyleReferenceTemplates(ctx, store, opp.productID.Int64)
			genFn := opts.GenerateCopyFn
			if genFn == nil {
				genFn = GenerateStyledChineseListing
			}
			genTitle, genDesc, genErr := genFn(ctx, opts.AIConfig, opp, extraLinkCtx, styleRefs)
			if genErr != nil {
				reason := "文案未就绪（已暂缓上架等待重试）：" + genErr.Error()
				slog.Warn("autolist skipped candidate: styled Chinese copy unavailable", "opp_id", opp.id, "title", opp.title, "error", genErr)
				if _, uErr := store.DB.ExecContext(ctx, `
					UPDATE opportunity_pool SET reject_reason = ?, updated_at = ? WHERE id = ?
				`, reason, db.FormatUTCTime(nowUTC), opp.id); uErr != nil {
					slog.Warn("persist copy unavailable reject_reason failed", "opp_id", opp.id, "error", uErr)
				}
				continue
			}
			title = truncateRunes(SanitizeListingText(genTitle), 30)
			desc = SanitizeListingText(genDesc)
			if title == "" || desc == "" || HasExcessiveUntranslatedEnglish(title, desc) {
				reason := "文案未就绪：AI 生成结果为空或含大段未翻译英文，已暂缓上架"
				slog.Warn("autolist skipped candidate: generated copy failed Chinese check", "opp_id", opp.id)
				_, _ = store.DB.ExecContext(ctx, `
					UPDATE opportunity_pool SET reject_reason = ?, updated_at = ? WHERE id = ?
				`, reason, db.FormatUTCTime(nowUTC), opp.id)
				continue
			}
		}

		// Mandatory Compliance Gate (on sanitized final copy).
		scanRes, sErr := scanFn(ctx, title, desc)
		if sErr != nil {
			slog.Warn("autolist compliance scan fallback", "opp_id", opp.id, "error", sErr)
			scanRes = compliance.ScanContent(title, desc)
		}
		if scanRes.Verdict == compliance.VerdictWarn {
			title = truncateRunes(SanitizeListingText(scanRes.SanitizedTitle), 30)
			desc = SanitizeListingText(scanRes.SanitizedDescription)
			scanRes, sErr = scanFn(ctx, title, desc)
			if sErr != nil {
				scanRes = compliance.ScanContent(title, desc)
			}
		}
		if !scanRes.Passed || scanRes.Verdict == compliance.VerdictBlock {
			reason := "合规闸门拦截：命中红线或站外引流词"
			if len(scanRes.Hits) > 0 && scanRes.Hits[0].Term != "" {
				reason = fmt.Sprintf("合规闸门拦截：命中违禁词「%s」", scanRes.Hits[0].Term)
			}
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'rejected', compliance_status = 'block', reject_reason = ?, updated_at = ? WHERE id = ?
			`, reason, db.FormatUTCTime(nowUTC), opp.id)
			rep.Rejected++
			continue
		}

		// Prepare image(s) with priority:
		//   1) Existing is_preset=1 template local images (ALL readable local images, up to 9!).
		//   2) Remote opp.imageURL via imgLoader with exponential backoff (15m -> 1h -> 6h -> 24h, max 4 tries).
		//   3) Optional AI image-gen fallback when no local preset exists AND (imageURL empty or imgLoader fails)
		//      AND imgGenCfg is configured AND autolist_ai_image_fallback_enabled is true.
		var candidateImgs []LocalImageAsset
		aiGenOCRVerified := false
		if presetAssets != nil && len(presetAssets.LocalImages) > 0 {
			candidateImgs = append(candidateImgs, presetAssets.LocalImages...)
		} else {
			if opp.imageNextRetryAt.Valid && strings.TrimSpace(opp.imageNextRetryAt.String) != "" {
				if nextAt, pErr := db.ParseUTCTime(opp.imageNextRetryAt.String); pErr == nil && nowUTC.Before(nextAt) {
					continue
				}
			}

			var remoteErrMsg string
			if strings.TrimSpace(opp.imageURL) == "" {
				remoteErrMsg = "上游未提供主图链接"
			} else {
				fetchedImg, fetchedExt, imgErr := imgLoader(ctx, opp.imageURL)
				if imgErr != nil {
					slog.Warn("autolist load image failed", "opp_id", opp.id, "fail_count", opp.imageFailCount+1, "error", imgErr)
					remoteErrMsg = "远程主图下载失败（超时或不可达）"
				} else {
					candidateImgs = []LocalImageAsset{{Bytes: fetchedImg, Ext: fetchedExt}}
				}
			}

			if len(candidateImgs) == 0 {
				if aiImgFallbackEnabled && (imgGenCfg.IsConfigured() || opts.GenerateImageFn != nil) {
					genPrompt := buildSanitizedImagePrompt(title, opp.categoryKey, "")
					pScan, pErr := scanFn(ctx, title, genPrompt)
					if pErr != nil {
						pScan = compliance.ScanContent(title, genPrompt)
					}
					if !pScan.Passed || pScan.Verdict == compliance.VerdictBlock {
						markOppOCRRejected(ctx, store, opp.id, "AI 生图提示词未通过合规校验", nowUTC)
						rep.Rejected++
						continue
					}

					genFn := opts.GenerateImageFn
					if genFn == nil {
						genFn = GenerateListingImage
					}
					genRelPath, genBytes, genErr := genFn(ctx, imgGenCfg, title, opp.categoryKey, "", opts.StaticRoot)
					if genErr != nil {
						if genRelPath != "" {
							cleanupStagedImages(opts.StaticRoot, []string{genRelPath})
						}
						slog.Warn("autolist AI image fallback generation failed", "opp_id", opp.id, "error", genErr)
						if recordImageFetchFailure(ctx, store, opp, "AI 主图生成失败："+genErr.Error(), nowUTC) {
							rep.Rejected++
						}
						continue
					}
					if len(genBytes) == 0 && strings.TrimSpace(genRelPath) != "" {
						if full, ok := resolveSafeLocalAsset(opts.StaticRoot, genRelPath); ok {
							genBytes, _ = os.ReadFile(full)
						}
					}
					if vErr := validateGeneratedImageBytes(genBytes); vErr != nil {
						cleanupStagedImages(opts.StaticRoot, []string{genRelPath})
						if recordImageFetchFailure(ctx, store, opp, vErr.Error(), nowUTC) {
							rep.Rejected++
						}
						continue
					}

					// Rule A / Rule B OCR gate on generated cover image BEFORE accepting.
					if ocrCfg.Enabled || (ocrCfg.HasExplicitConfig() && ocrCfg.IsConfigured()) {
						scanCfg := ocrCfg
						scanCfg.Enabled = true
						ocrRes, ocrErr := compliance.ScanImageBytesWithOCR(ctx, store, scanCfg, genBytes)
						if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
							cleanupStagedImages(opts.StaticRoot, []string{genRelPath})
							markOppOCRRejected(ctx, store, opp.id, ocrBlockReason(ocrRes, ocrErr), nowUTC)
							rep.Rejected++
							continue
						}
						aiGenOCRVerified = true
					}

					genExt := normalizeGrowthImageExt(filepath.Ext(genRelPath), genBytes)
					if genRelPath != "" {
						cleanupStagedImages(opts.StaticRoot, []string{genRelPath})
					}
					candidateImgs = []LocalImageAsset{{Bytes: genBytes, Ext: genExt}}
				} else {
					if recordImageFetchFailure(ctx, store, opp, remoteErrMsg, nowUTC) {
						rep.Rejected++
					}
					continue
				}
			}
		}

		// Perceptual dHash dedup check uses the cover (first) image.
		candHash, hErr := ComputeDHashBytes(candidateImgs[0].Bytes)
		if hErr != nil {
			if recordImageFetchFailure(ctx, store, opp, "主图格式不支持或无法解码", nowUTC) {
				rep.Rejected++
			}
			continue
		}
		if opp.imageFailCount > 0 || opp.imageNextRetryAt.Valid {
			clearImageFetchFailure(ctx, store, opp.id, nowUTC)
		}

		// Mandatory Dedup Gate (title similarity + perceptual image hash).
		chosenTitle := title
		dedup := CheckListingDedup(chosenTitle, []uint64{candHash}, existingTitles, existingHashes, DefaultMaxTitleSimilarity, DefaultMinImageHammingDist)
		if !dedup.Passed && dedup.MaxTitleSimilarity >= DefaultMaxTitleSimilarity {
			// Rotate leading tag around the chosen Chinese/template title (never raw English opp.title!).
			for _, alt := range CandidateTitleVariants(title) {
				altScan := compliance.ScanContent(alt, desc)
				if !altScan.Passed || altScan.Verdict == compliance.VerdictBlock {
					continue
				}
				altTitle := truncateRunes(SanitizeListingText(altScan.SanitizedTitle), 30)
				tryDedup := CheckListingDedup(altTitle, []uint64{candHash}, existingTitles, existingHashes, DefaultMaxTitleSimilarity, DefaultMinImageHammingDist)
				if tryDedup.Passed {
					chosenTitle = altTitle
					dedup = tryDedup
					break
				}
			}
		}
		if !dedup.Passed {
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'rejected', reject_reason = ?, updated_at = ? WHERE id = ?
			`, "去重闸门拦截："+dedup.Reason, db.FormatUTCTime(nowUTC), opp.id)
			rep.Rejected++
			continue
		}

		// Refresh and stage ALL candidate images (up to 9) under StaticRoot/uploads/autolist.
		stagedImgPaths := make([]string, 0, len(candidateImgs))
		for idx, ci := range candidateImgs {
			if idx >= maxXianyuImages {
				break
			}
			refBytes, refExt, _, _, refErr := xianyu.RefreshImageBytesForRelist(ci.Bytes, ci.Ext)
			if refErr != nil {
				refBytes = ci.Bytes
				refExt = ci.Ext
				if refExt == "" {
					refExt = ".jpg"
				}
			}
			relPath, stageErr := stageAutolistImage(opts.StaticRoot, opp.id, refBytes, refExt)
			if stageErr != nil {
				cleanupStagedImages(opts.StaticRoot, stagedImgPaths)
				return rep, stageErr
			}
			stagedImgPaths = append(stagedImgPaths, relPath)
		}

		// Rule A Pre-Publish OCR Gate: scan all staged images when image_ocr_enabled == true
		// BEFORE creating an active product rule or calling PublishItem.
		if ocrCfg.Enabled {
			if !ocrCfg.IsConfigured() {
				cleanupStagedImages(opts.StaticRoot, stagedImgPaths)
				markOppOCRRejected(ctx, store, opp.id, "已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口", nowUTC)
				rep.Rejected++
				continue
			}
			for idx, relPath := range stagedImgPaths {
				if aiGenOCRVerified && idx == 0 {
					continue
				}
				ocrRes, ocrErr := compliance.ScanImageFileOrURLWithOCR(ctx, store, ocrCfg, opts.StaticRoot, relPath)
				if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
					cleanupStagedImages(opts.StaticRoot, stagedImgPaths)
					markOppOCRRejected(ctx, store, opp.id, ocrBlockReason(ocrRes, ocrErr), nowUTC)
					rep.Rejected++
					continue candidateLoop
				}
			}
		}

		// P0: Atomically ensure an active supplier-mode `products` fulfillment rule exists
		// BEFORE calling PublishItem so a paid order can never land on an unbound item.
		ruleRes, ruleErr := EnsureProductRuleForOpportunity(ctx, store, opp, cfg.MinProfitCNY, nowUTC)
		if ruleErr != nil {
			reason := "自动创建发货规则失败（已阻止上架）：" + ruleErr.Error()
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'rejected', reject_reason = ?, updated_at = ? WHERE id = ?
			`, reason, db.FormatUTCTime(nowUTC), opp.id); uErr != nil {
				slog.Warn("update rejected opportunity after rule error failed", "opp_id", opp.id, "error", uErr)
			}
			rep.Rejected++
			continue
		}
		boundProductID := ruleRes.ProductID

		// Enforce RiskGuard mutation rate limit before publishing.
		if opts.RiskGuard != nil {
			if rlErr := opts.RiskGuard.EnforceAccountRateLimit(ctx, target.id, 0); rlErr != nil {
				if ruleRes.DeactivateOnFail {
					DeactivateOrphanProductRule(ctx, store, boundProductID, nowUTC)
				}
				reason := fmt.Sprintf("账号 #%d 触发风控限流：%v", target.id, rlErr)
				_ = PauseAutolist(ctx, store, opts.NotifySvc, reason)
				rep.Paused = true
				rep.SkippedReason = "risk_rate_limit"
				return rep, nil
			}
		}

		var fishShopPtr *bool
		if strings.EqualFold(target.sellerType, "fish_shop") {
			v := true
			fishShopPtr = &v
		} else if strings.EqualFold(target.sellerType, "personal") {
			v := false
			fishShopPtr = &v
		}

		pubRes := pubFn(ctx, target.cookie, xianyu.PublishInput{
			Title:          chosenTitle,
			Description:    desc,
			PriceCNY:       opp.suggestedPriceCNY,
			Quantity:       1,
			ShippingMethod: "none",
			ImagePaths:     stagedImgPaths,
			StaticRoot:     opts.StaticRoot,
			FishShop:       fishShopPtr,
		}, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(store, target.id),
		})

		if pubRes == nil || !pubRes.Success || strings.TrimSpace(pubRes.ItemID) == "" {
			if ruleRes.DeactivateOnFail {
				DeactivateOrphanProductRule(ctx, store, boundProductID, nowUTC)
			}
			errMsg := "发布失败"
			if pubRes != nil && strings.TrimSpace(pubRes.Message) != "" {
				errMsg = strings.TrimSpace(pubRes.Message)
			}
			if opts.RiskGuard != nil && pubRes != nil {
				opts.RiskGuard.InspectPlatformResultForRisk(ctx, store, target.id, map[string]any{
					"success":         false,
					"message":         errMsg,
					"account_invalid": pubRes.AccountInvalid,
				})
			}
			if IsRiskError(errMsg) {
				_ = PauseAutolist(ctx, store, opts.NotifySvc, fmt.Sprintf("上架触发风控（账号 #%d）：%s", target.id, errMsg))
				rep.Paused = true
				rep.SkippedReason = "publish_risk_blocked"
				return rep, nil
			}
			if IsViolationError(errMsg) {
				if bErr := BlacklistCategory(ctx, store, opts.NotifySvc, opp.categoryKey, opp.id, "上架违规/被拒："+errMsg); bErr != nil {
					return rep, bErr
				}
				blacklistedCats[opp.categoryKey] = true
				rep.Blacklisted++
				continue
			}
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE opportunity_pool SET status = 'rejected', reject_reason = ?, updated_at = ? WHERE id = ?
			`, "发布失败："+errMsg, db.FormatUTCTime(nowUTC), opp.id)
			rep.Rejected++
			return rep, nil
		}

		// Publish succeeded! Persist platform_items bound to boundProductID (never NULL)
		// and with last_core_edit_at to activate Phase 0's 7-day cooldown.
		newItemID := strings.TrimSpace(pubRes.ItemID)
		nowStr := db.FormatUTCTime(nowUTC)
		imgJSONBytes, _ := json.Marshal(stagedImgPaths)
		if _, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (
				account_id, product_id, item_id, title, description, price_cny, quantity,
				status, image_urls_json, last_core_edit_at, synced_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, 1, 'online', ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, item_id) DO UPDATE SET
				product_id = excluded.product_id,
				title = excluded.title,
				description = excluded.description,
				price_cny = excluded.price_cny,
				status = 'online',
				image_urls_json = excluded.image_urls_json,
				last_core_edit_at = excluded.last_core_edit_at,
				synced_at = excluded.synced_at,
				updated_at = excluded.updated_at
		`, target.id, boundProductID, newItemID, chosenTitle, desc, opp.suggestedPriceCNY, string(imgJSONBytes), nowStr, nowStr, nowStr, nowStr); iErr != nil {
			return rep, fmt.Errorf("persist autolist platform_item %s: %w", newItemID, iErr)
		}

		newStatus := StatusListed
		if requiresProbation {
			newStatus = StatusProbation
			rep.Probation++
		}
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = ?, product_id = ?, listed_item_id = ?, listed_title = ?, listed_account_id = ?, listed_at = ?, reject_reason = '', updated_at = ?
			WHERE id = ?
		`, newStatus, boundProductID, newItemID, chosenTitle, target.id, nowStr, nowStr, opp.id); uErr != nil {
			return rep, fmt.Errorf("update opportunity_pool %d after publish: %w", opp.id, uErr)
		}

		// Best-effort preset template creation (is_preset=1, status='preset') reusing published copy & local image.
		// Failures log a warning + audit_logs entry and NEVER roll back the already-published listing.
		presetFn := opts.EnsurePresetFn
		if presetFn == nil {
			presetFn = EnsurePresetTemplateForProduct
		}
		presetID, presetCreated, presetErr := presetFn(ctx, store, PresetTemplateInput{
			ProductID:       boundProductID,
			AccountID:       target.id,
			Title:           chosenTitle,
			Description:     desc,
			PriceCNY:        opp.suggestedPriceCNY,
			ImagePaths:      stagedImgPaths,
			UseExactCopy:    true,
			AIConfig:        opts.AIConfig,
			Opp:             opp,
			NowUTC:          nowUTC,
			GenerateCopyFn:  opts.GenerateCopyFn,
			LinkExtractOpts: opts.LinkExtractOpts,
		})
		if extraLinkCtx != "" && boundProductID > 0 {
			// Best-effort persist sanitized usage notes into products.faq_guide when empty.
			if _, fErr := store.DB.ExecContext(ctx, `
				UPDATE products SET faq_guide = ?, updated_at = ?
				WHERE id = ? AND TRIM(COALESCE(faq_guide, '')) = ''
			`, truncateRunes(SanitizeListingText(extraLinkCtx), 1500), nowStr, boundProductID); fErr != nil {
				slog.Warn("persist extracted faq_guide failed", "product_id", boundProductID, "error", fErr)
			}
		}
		if presetErr != nil {
			slog.Warn("autolist create preset template failed (listing kept online)", "opp_id", opp.id, "product_id", boundProductID, "item_id", newItemID, "error", presetErr)
			if lErr := store.LogAudit(ctx, "autopilot", "autolist.preset_failed", fmt.Sprintf("item=%s opp=%d product=%d err=%v", newItemID, opp.id, boundProductID, presetErr)); lErr != nil {
				slog.Warn("log autolist.preset_failed audit failed", "error", lErr)
			}
		}

		// Schedule next eligible publish >= 1 hour later with 0-30m random jitter.
		extra := time.Duration(rand.Int64N(int64(maxJitterExtra)))
		if opts.JitterFn != nil {
			extra = opts.JitterFn(maxJitterExtra)
			if extra < 0 {
				extra = 0
			}
		}
		nextAt := nowUTC.Add(minAccountSpacing + extra)
		if sErr := store.SetSetting(ctx, fmt.Sprintf("autolist_next_at_%d", target.id), db.FormatUTCTime(nextAt)); sErr != nil {
			slog.Warn("save autolist_next_at failed", "account_id", target.id, "error", sErr)
		}

		if logErr := store.LogAudit(ctx, "autopilot", "autolist.publish", fmt.Sprintf(
			"item=%s opp=%d product=%d preset=%d preset_created=%v sku=%s auto_sku=%s category=%s status=%s price=%.2f score=%.1f",
			newItemID, opp.id, boundProductID, presetID, presetCreated, opp.upstreamSKU, ruleRes.SKUCode, opp.categoryKey, newStatus, opp.suggestedPriceCNY, opp.score,
		)); logErr != nil {
			slog.Warn("log autolist.publish audit failed", "error", logErr)
		}
		if opts.NotifySvc != nil {
			ruleHint := fmt.Sprintf("已自动绑定发货规则 `#%d`（`%s`）", boundProductID, ruleRes.SKUCode)
			if !ruleRes.CreatedNew {
				ruleHint = fmt.Sprintf("已复用发货规则 `#%d`（`%s`）", boundProductID, ruleRes.SKUCode)
			}
			nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			opts.NotifySvc.Send(nCtx, "publish_result", "自动扩品已上架新商品",
				fmt.Sprintf("已上架 **%s**（`%s`），售价 **¥%.2f**，状态：`%s`，得分 **%.1f**。\n> %s",
					chosenTitle, newItemID, opp.suggestedPriceCNY, newStatus, opp.score, ruleHint), false)
			cancel()
		}

		// Optional post-list exact search probe to detect shadow-banning.
		if opts.ProbeSearchFn != nil {
			blocked, pReason, probeErr := opts.ProbeSearchFn(ctx, target.id, target.cookie, chosenTitle)
			if probeErr != nil {
				slog.Warn("autolist post-publish search probe error", "item_id", newItemID, "error", probeErr)
			} else if blocked {
				reason := strings.TrimSpace(pReason)
				if reason == "" {
					reason = "精准搜索探针未命中（疑似搜索屏蔽）"
				}
				_ = BlacklistCategory(ctx, store, opts.NotifySvc, opp.categoryKey, opp.id, reason)
				rep.Blacklisted++
			}
		}

		rep.Published++
		rep.ListedItemIDs = append(rep.ListedItemIDs, newItemID)
		// Publish at most 1 item per tick so spacing is strictly enforced.
		return rep, nil
	}

	if rep.Published == 0 && rep.SkippedReason == "" {
		rep.SkippedReason = "no_eligible_candidate"
	}
	return rep, nil
}

func stageAutolistImage(staticRoot string, oppID int64, imgBytes []byte, ext string) (string, error) {
	baseDir := strings.TrimSpace(staticRoot)
	if baseDir == "" {
		baseDir = "data"
	}
	dir := filepath.Join(baseDir, "uploads", "autolist")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create autolist image dir: %w", err)
	}
	normExt := strings.ToLower(strings.TrimSpace(ext))
	if normExt != ".png" && normExt != ".jpg" && normExt != ".jpeg" && normExt != ".gif" {
		normExt = ".jpg"
	}
	shortUID := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	fileName := fmt.Sprintf("auto_%d_%s%s", oppID, shortUID, normExt)
	fullPath := filepath.Join(dir, fileName)
	if err := os.WriteFile(fullPath, imgBytes, 0o644); err != nil {
		return "", fmt.Errorf("write autolist image: %w", err)
	}
	return "/uploads/autolist/" + fileName, nil
}

func defaultLoadImageBytes(ctx context.Context, rawURL string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, "", errors.New("image url is empty")
	}
	validated, err := security.ValidateURL(ctx, trimmed, security.SSRFOptions{
		AllowPrivate: false,
		ResolveDNS:   true,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return nil, "", fmt.Errorf("validate image url: %w", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, validated, nil)
	if err != nil {
		return nil, "", fmt.Errorf("build image request: %w", err)
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("download image HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAutolistImageBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read image body: %w", err)
	}
	if len(data) > maxAutolistImageBytes {
		return nil, "", fmt.Errorf("image exceeds max allowed size")
	}
	ext := strings.ToLower(filepath.Ext(strings.Split(trimmed, "?")[0]))
	if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && ext != ".gif" {
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "png") {
			ext = ".png"
		} else {
			ext = ".jpg"
		}
	}
	return data, ext, nil
}

func countOnlineItems(ctx context.Context, store *db.Store) (int, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM platform_items WHERE LOWER(status) = 'online'`).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("count online platform_items: %w", err)
	}
	return cnt, nil
}

func countListedSince(ctx context.Context, store *db.Store, sinceUTC time.Time) (int, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM opportunity_pool
		WHERE status IN ('listed', 'probation')
		  AND listed_at IS NOT NULL AND listed_at >= ?
	`, db.FormatUTCTime(sinceUTC)).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("count autolist published today: %w", err)
	}
	return cnt, nil
}

func loadAutolistAccounts(ctx context.Context, store *db.Store) ([]autolistAccount, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, cookie, COALESCE(seller_type, ''), COALESCE(keepalive_status, '')
		FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query autolist accounts: %w", err)
	}
	var raw []autolistAccount
	for rows.Next() {
		var a autolistAccount
		if scanErr := rows.Scan(&a.id, &a.cookie, &a.sellerType, &a.keepaliveStat); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan autolist account: %w", scanErr)
		}
		raw = append(raw, a)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate autolist accounts: %w", rErr)
	}
	_ = rows.Close()

	out := make([]autolistAccount, 0, len(raw))
	for _, a := range raw {
		opened, decErr := store.OpenCookie(a.cookie)
		if decErr != nil {
			slog.Warn("autolist decrypt account cookie failed", "account_id", a.id, "error", decErr)
			continue
		}
		a.cookie = opened
		out = append(out, a)
	}
	return out, nil
}

func isPolishRiskPaused(ctx context.Context, store *db.Store, accID int64, nowUTC time.Time) (bool, string) {
	raw, found, err := store.GetSetting(ctx, fmt.Sprintf("polish_risk_paused_until_%d", accID), "")
	if err != nil || !found || strings.TrimSpace(raw) == "" {
		return false, ""
	}
	until, pErr := db.ParseUTCTime(raw)
	if pErr != nil || !until.After(nowUTC) {
		return false, ""
	}
	reason, _, _ := store.GetSetting(ctx, fmt.Sprintf("polish_risk_reason_%d", accID), "")
	return true, strings.TrimSpace(reason)
}

func isAccountAutolistReady(ctx context.Context, store *db.Store, accID int64, nowUTC time.Time) (bool, error) {
	if rawNext, found, err := store.GetSetting(ctx, fmt.Sprintf("autolist_next_at_%d", accID), ""); err == nil && found && strings.TrimSpace(rawNext) != "" {
		if nextAt, pErr := db.ParseUTCTime(rawNext); pErr == nil && nowUTC.Before(nextAt) {
			return false, nil
		}
	}
	var lastRaw sql.NullString
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT MAX(listed_at) FROM opportunity_pool WHERE listed_account_id = ? AND listed_at IS NOT NULL
	`, accID).Scan(&lastRaw); err != nil {
		return false, fmt.Errorf("query last autolist timestamp for account %d: %w", accID, err)
	}
	if lastRaw.Valid && strings.TrimSpace(lastRaw.String) != "" {
		if lastAt, pErr := db.ParseUTCTime(lastRaw.String); pErr == nil && nowUTC.Sub(lastAt) < minAccountSpacing {
			return false, nil
		}
	}
	return true, nil
}

func loadCandidateOpportunities(ctx context.Context, store *db.Store) ([]opportunityRow, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, supplier_id, upstream_sku, COALESCE(supplier_params_json, '{}'), product_id,
		       title, COALESCE(description, ''), COALESCE(image_url, ''),
		       COALESCE(image_fail_count, 0), COALESCE(image_fail_reason, ''), image_next_retry_at,
		       category_key, category_risk, cost_cny, suggested_price_cny, compliance_status, score
		FROM opportunity_pool
		WHERE status = 'candidate' AND compliance_status != 'block'
		ORDER BY score DESC, id ASC
		LIMIT 50
	`)
	if err != nil {
		return nil, fmt.Errorf("query candidate opportunities: %w", err)
	}
	defer rows.Close()

	var out []opportunityRow
	for rows.Next() {
		var o opportunityRow
		if scanErr := rows.Scan(
			&o.id, &o.supplierID, &o.upstreamSKU, &o.supplierParamsJSON, &o.productID,
			&o.title, &o.description, &o.imageURL,
			&o.imageFailCount, &o.imageFailReason, &o.imageNextRetryAt,
			&o.categoryKey, &o.categoryRisk, &o.costCNY, &o.suggestedPriceCNY, &o.complianceStatus, &o.score,
		); scanErr != nil {
			return nil, fmt.Errorf("scan candidate opportunity: %w", scanErr)
		}
		out = append(out, o)
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, fmt.Errorf("iterate candidate opportunities: %w", rErr)
	}
	return out, nil
}

func loadAccountOnlineTitlesAndImages(ctx context.Context, store *db.Store, accID int64) ([]string, []string, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT COALESCE(title, ''), COALESCE(image_urls_json, '[]')
		FROM platform_items
		WHERE account_id = ? AND LOWER(status) = 'online'
	`, accID)
	if err != nil {
		return nil, nil, fmt.Errorf("query account online items: %w", err)
	}
	defer rows.Close()

	var titles, imgs []string
	for rows.Next() {
		var title, imgJSON string
		if scanErr := rows.Scan(&title, &imgJSON); scanErr != nil {
			return nil, nil, fmt.Errorf("scan account online item: %w", scanErr)
		}
		if t := strings.TrimSpace(title); t != "" {
			titles = append(titles, t)
		}
		var parsed []string
		if json.Unmarshal([]byte(strings.TrimSpace(imgJSON)), &parsed) == nil {
			for _, u := range parsed {
				if trimmed := strings.TrimSpace(u); trimmed != "" {
					imgs = append(imgs, trimmed)
				}
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, nil, fmt.Errorf("iterate account online items: %w", rErr)
	}
	return titles, imgs, nil
}

func computeLocalImageHashes(paths []string, staticRoot string) []uint64 {
	base := strings.TrimSpace(staticRoot)
	if base == "" {
		base = "data"
	}
	var out []uint64
	for _, p := range paths {
		if !strings.HasPrefix(p, "/uploads/") && !strings.HasPrefix(p, "/listing_images/") {
			continue
		}
		full := filepath.Join(base, filepath.FromSlash(strings.TrimPrefix(p, "/")))
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if h, hErr := ComputeDHashBytes(data); hErr == nil {
			out = append(out, h)
		}
	}
	return out
}

func hasOnlineItemForProduct(ctx context.Context, store *db.Store, productID int64) (bool, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM platform_items WHERE product_id = ? AND LOWER(status) = 'online'
	`, productID).Scan(&cnt); err != nil {
		return false, fmt.Errorf("check online item for product %d: %w", productID, err)
	}
	return cnt > 0, nil
}

// checkCategoryProbationAllowed enforces: for account/edu/unknown categories,
// the first SKU is allowed (published as probation); any subsequent SKU requires
// at least one non-refunded sale and zero violations/blacklists in the same category_key.
func checkCategoryProbationAllowed(ctx context.Context, store *db.Store, categoryKey string, blacklistedCats map[string]bool) (bool, error) {
	if blacklistedCats[categoryKey] {
		return false, nil
	}
	type catOpp struct {
		status          string
		listedItemID    string
		productID       sql.NullInt64
		violationReason string
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT status, COALESCE(listed_item_id, ''), product_id, COALESCE(violation_reason, '')
		FROM opportunity_pool
		WHERE category_key = ? AND status IN ('probation', 'listed', 'blacklisted')
	`, categoryKey)
	if err != nil {
		return false, fmt.Errorf("query category probation state %s: %w", categoryKey, err)
	}
	var list []catOpp
	for rows.Next() {
		var co catOpp
		if scanErr := rows.Scan(&co.status, &co.listedItemID, &co.productID, &co.violationReason); scanErr != nil {
			_ = rows.Close()
			return false, fmt.Errorf("scan category probation row: %w", scanErr)
		}
		list = append(list, co)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return false, fmt.Errorf("iterate category probation rows: %w", rErr)
	}
	_ = rows.Close()

	activeCount := 0
	for _, co := range list {
		if co.status == StatusBlacklisted || strings.TrimSpace(co.violationReason) != "" {
			return false, nil
		}
		if co.status == StatusProbation || co.status == StatusListed {
			activeCount++
		}
	}
	// First item in this category is allowed (will be marked as probation).
	if activeCount == 0 {
		return true, nil
	}
	// Subsequent items require at least one proven non-refunded sale in this category.
	for _, co := range list {
		if co.status != StatusProbation && co.status != StatusListed {
			continue
		}
		ok, sErr := hasProvenSale(ctx, store, co.listedItemID, co.productID)
		if sErr != nil {
			return false, sErr
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func isAutolistAIImageFallbackEnabled(ctx context.Context, store *db.Store) bool {
	if store == nil {
		return true
	}
	raw, found, err := store.GetSetting(ctx, "autolist_ai_image_fallback_enabled", "")
	if err != nil || !found {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func markOppOCRRejected(ctx context.Context, store *db.Store, oppID int64, reason string, nowUTC time.Time) {
	if store == nil || store.DB == nil || oppID <= 0 {
		return
	}
	clean := strings.TrimSpace(reason)
	if clean == "" {
		clean = "未通过主图 OCR 合规扫描"
	}
	msg := clean
	if !strings.HasPrefix(msg, "主图OCR合规拦截") && !strings.HasPrefix(msg, "主图 OCR 合规拦截") {
		msg = "主图OCR合规拦截：" + msg
	}
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE opportunity_pool
		SET status = 'rejected', reject_reason = ?, updated_at = ?
		WHERE id = ?
	`, msg, db.FormatUTCTime(nowUTC), oppID); err != nil {
		slog.Warn("mark opportunity OCR rejected failed", "opp_id", oppID, "error", err)
	}
}
