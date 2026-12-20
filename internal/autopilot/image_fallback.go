package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	maxImageFailRetries      = 4
	imageExhaustedRejectText = "主图获取失败,请在商品模板里为该商品补一张自有图片后再扫描"
)

func imageRetryBackoff(failCount int) time.Duration {
	switch failCount {
	case 1:
		return 15 * time.Minute
	case 2:
		return 1 * time.Hour
	case 3:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func resolveSafeLocalAsset(staticRoot, relURL string) (string, bool) {
	trimmed := strings.TrimSpace(relURL)
	if !strings.HasPrefix(trimmed, "/uploads/") && !strings.HasPrefix(trimmed, "/listing_images/") {
		return "", false
	}
	base := strings.TrimSpace(staticRoot)
	if base == "" {
		base = "data"
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", false
	}
	relClean := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(trimmed, "/")))
	if strings.HasPrefix(relClean, "..") || filepath.IsAbs(relClean) {
		return "", false
	}
	full := filepath.Join(absBase, relClean)
	if !strings.HasPrefix(full, absBase+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

// LocalImageAsset holds a validated local image loaded from an existing preset template.
type LocalImageAsset struct {
	Bytes   []byte
	Ext     string
	RelPath string
}

// PresetAssets captures reusable Chinese copy and up to 9 local images from an `is_preset=1` template.
type PresetAssets struct {
	PresetID    int64
	Title       string
	Description string
	LocalImages []LocalImageAsset
}

const maxXianyuImages = 9

// loadLocalPresetAssetsForProduct loads the first `is_preset=1` template bound to productID,
// returning its copy and ALL readable local images (up to Xianyu's 9-image limit).
func loadLocalPresetAssetsForProduct(ctx context.Context, store *db.Store, productID int64, staticRoot string) *PresetAssets {
	if store == nil || store.Reader() == nil || productID <= 0 {
		return nil
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, COALESCE(title, ''), COALESCE(description, ''), COALESCE(image_paths, '[]')
		FROM listings
		WHERE product_id = ? AND is_preset = 1
		ORDER BY id ASC
	`, productID)
	if err != nil {
		return nil
	}
	type rawPreset struct {
		id      int64
		title   string
		desc    string
		imgJSON string
	}
	var list []rawPreset
	for rows.Next() {
		var rp rawPreset
		if rows.Scan(&rp.id, &rp.title, &rp.desc, &rp.imgJSON) == nil {
			list = append(list, rp)
		}
	}
	_ = rows.Close()
	if len(list) == 0 {
		return nil
	}

	assets := &PresetAssets{
		PresetID:    list[0].id,
		Title:       strings.TrimSpace(list[0].title),
		Description: strings.TrimSpace(list[0].desc),
	}
	seenPaths := make(map[string]struct{})
	for _, rp := range list {
		if assets.Title == "" && strings.TrimSpace(rp.title) != "" {
			assets.Title = strings.TrimSpace(rp.title)
		}
		if assets.Description == "" && strings.TrimSpace(rp.desc) != "" {
			assets.Description = strings.TrimSpace(rp.desc)
		}
		var paths []string
		if json.Unmarshal([]byte(strings.TrimSpace(rp.imgJSON)), &paths) != nil {
			continue
		}
		for _, p := range paths {
			if len(assets.LocalImages) >= maxXianyuImages {
				break
			}
			full, ok := resolveSafeLocalAsset(staticRoot, p)
			if !ok {
				continue
			}
			if _, dup := seenPaths[full]; dup {
				continue
			}
			data, rErr := os.ReadFile(full)
			if rErr != nil || len(data) == 0 {
				continue
			}
			seenPaths[full] = struct{}{}
			ext := strings.ToLower(filepath.Ext(full))
			if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && ext != ".gif" {
				ext = ".jpg"
			}
			assets.LocalImages = append(assets.LocalImages, LocalImageAsset{
				Bytes:   data,
				Ext:     ext,
				RelPath: strings.TrimSpace(p),
			})
		}
	}
	return assets
}

// loadLocalPresetImageForProduct returns the first readable local image file stored
// on an `is_preset=1` listing template bound to productID.
func loadLocalPresetImageForProduct(ctx context.Context, store *db.Store, productID int64, staticRoot string) ([]byte, string, bool) {
	assets := loadLocalPresetAssetsForProduct(ctx, store, productID, staticRoot)
	if assets == nil || len(assets.LocalImages) == 0 {
		return nil, "", false
	}
	first := assets.LocalImages[0]
	return first.Bytes, first.Ext, true
}

// recordImageFetchFailure persists retry count, reason, and exponential backoff
// (15m -> 1h -> 6h -> 24h). After 4 consecutive failures, status transitions to
// 'rejected' with a clear plain-Chinese reason so the UI surfaces it immediately.
// Returns true if the candidate reached terminal 'rejected' state on this failure.
func recordImageFetchFailure(ctx context.Context, store *db.Store, opp opportunityRow, reason string, nowUTC time.Time) bool {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "主图获取失败"
	}
	newCount := opp.imageFailCount + 1
	nowStr := db.FormatUTCTime(nowUTC)

	if newCount >= maxImageFailRetries {
		if _, err := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = 'rejected',
			    image_fail_count = ?,
			    image_fail_reason = ?,
			    image_next_retry_at = NULL,
			    reject_reason = ?,
			    updated_at = ?
			WHERE id = ?
		`, newCount, cleanReason, imageExhaustedRejectText, nowStr, opp.id); err != nil {
			slog.Warn("persist exhausted image failure failed", "opp_id", opp.id, "error", err)
		}
		return true
	}

	nextRetry := db.FormatUTCTime(nowUTC.Add(imageRetryBackoff(newCount)))
	visibleReason := fmt.Sprintf("主图获取失败（第 %d/%d 次，稍后重试）：%s", newCount, maxImageFailRetries, cleanReason)
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE opportunity_pool
		SET image_fail_count = ?,
		    image_fail_reason = ?,
		    image_next_retry_at = ?,
		    reject_reason = ?,
		    updated_at = ?
		WHERE id = ?
	`, newCount, cleanReason, nextRetry, visibleReason, nowStr, opp.id); err != nil {
		slog.Warn("persist image retry backoff failed", "opp_id", opp.id, "error", err)
	}
	return false
}

func clearImageFetchFailure(ctx context.Context, store *db.Store, oppID int64, nowUTC time.Time) {
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE opportunity_pool
		SET image_fail_count = 0,
		    image_fail_reason = '',
		    image_next_retry_at = NULL,
		    reject_reason = CASE WHEN reject_reason LIKE '主图获取失败%' THEN '' ELSE reject_reason END,
		    updated_at = ?
		WHERE id = ?
	`, db.FormatUTCTime(nowUTC), oppID); err != nil {
		slog.Warn("clear image failure state failed", "opp_id", oppID, "error", err)
	}
}

// RecoverImageFailedCandidates restores rows rejected by image fetch failure back to
// 'candidate' (and clears failure counters) once the seller adds a readable local image
// to the bound `is_preset=1` template.
func RecoverImageFailedCandidates(ctx context.Context, store *db.Store, staticRoot string) (int, error) {
	if store == nil || store.DB == nil {
		return 0, fmt.Errorf("store is nil")
	}
	type imgFailRow struct {
		id        int64
		productID int64
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, product_id
		FROM opportunity_pool
		WHERE status = 'rejected'
		  AND COALESCE(image_fail_count, 0) > 0
		  AND product_id IS NOT NULL
		  AND product_id > 0
		  AND compliance_status != 'block'
		  AND in_stock = 1
	`)
	if err != nil {
		return 0, fmt.Errorf("query image-failed rows: %w", err)
	}
	var list []imgFailRow
	for rows.Next() {
		var r imgFailRow
		if scanErr := rows.Scan(&r.id, &r.productID); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan image-failed row: %w", scanErr)
		}
		list = append(list, r)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate image-failed rows: %w", rErr)
	}
	_ = rows.Close()

	recovered := 0
	nowStr := db.FormatUTCTime(db.NowUTC())
	for _, r := range list {
		if _, _, found := loadLocalPresetImageForProduct(ctx, store, r.productID, staticRoot); !found {
			continue
		}
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = 'candidate',
			    image_fail_count = 0,
			    image_fail_reason = '',
			    image_next_retry_at = NULL,
			    reject_reason = '',
			    updated_at = ?
			WHERE id = ? AND status = 'rejected'
		`, nowStr, r.id); uErr != nil {
			return recovered, fmt.Errorf("recover image-failed opp %d: %w", r.id, uErr)
		}
		recovered++
	}
	return recovered, nil
}
