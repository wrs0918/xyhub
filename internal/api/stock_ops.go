package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

var safeFilenameRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

const (
	// stockUnlockedAvailSQL matches ONLY unlocked, unconsumed rows (excluding 'locked', 'consumed', 'expired').
	stockUnlockedAvailSQL = `COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available' AND consumed_at IS NULL`
	stockLockedSQL        = `status = 'locked' AND consumed_at IS NULL`
	stockConsumedSQL      = `(consumed_at IS NOT NULL OR status = 'consumed')`
)

type stockItemDTO struct {
	ID            int64   `json:"id"`
	ProductID     int64   `json:"product_id"`
	ContentMasked string  `json:"content_masked"`
	Status        string  `json:"status"` // available | locked | consumed | expired
	Locked        bool    `json:"locked"`
	Consumed      bool    `json:"consumed"`
	Expired       bool    `json:"expired"`
	BatchTag      string  `json:"batch_tag"`
	ExpiresAt     *string `json:"expires_at"`
	OrderID       *int64  `json:"order_id,omitempty"`
	OrderNo       *string `json:"order_no"`
	LockedAt      *string `json:"locked_at,omitempty"`
	LockExpiresAt *string `json:"lock_expires_at,omitempty"`
	CreatedAt     string  `json:"created_at"`
	ConsumedAt    *string `json:"consumed_at"`
}

// NormalizeStockLine strips CR/LF and outer whitespace, returning the canonical card-key
// string and its SHA-256 hex digest. Empty/blank lines return ok=false.
func NormalizeStockLine(raw string) (string, string, bool) {
	cleaned := strings.ReplaceAll(raw, "\r", "")
	line := strings.TrimSpace(cleaned)
	if line == "" {
		return "", "", false
	}
	sum := sha256.Sum256([]byte(line))
	return line, hex.EncodeToString(sum[:]), true
}

// ExtractStockLines normalizes and flattens card-keys provided via `items`, `lines`, and/or `content`.
func ExtractStockLines(items, lines []string, content string) []string {
	out := make([]string, 0, len(items)+len(lines)+8)
	appendRaw := func(s string) {
		normalized := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
		for _, part := range strings.Split(normalized, "\n") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	for _, it := range items {
		appendRaw(it)
	}
	for _, ln := range lines {
		appendRaw(ln)
	}
	if strings.TrimSpace(content) != "" {
		appendRaw(content)
	}
	return out
}

func (s *Server) countAvailableStock(ctx context.Context, productID int64) int {
	nowStr := db.FormatUTCTime(db.NowUTC())
	var avail int
	if err := s.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inventory_items
		WHERE product_id = ? AND `+stockUnlockedAvailSQL+` AND `+db.StockUnexpiredCond,
		productID, nowStr,
	).Scan(&avail); err != nil {
		slog.Warn("countAvailableStock failed", "product_id", productID, "err", err)
	}
	return avail
}

func (s *Server) ensureProductExists(ctx context.Context, productID int64) (string, error) {
	var sku string
	err := s.Store.Reader().QueryRowContext(ctx, `SELECT sku_code FROM products WHERE id = ?`, productID).Scan(&sku)
	if err != nil {
		return "", err
	}
	return sku, nil
}

func resolveStockRouteProductID(r *http.Request, bodyProductID int64) (int64, bool, error) {
	if rawID := strings.TrimSpace(chi.URLParam(r, "id")); rawID != "" {
		pid, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || pid <= 0 {
			return 0, true, fmt.Errorf("无效的商品 ID")
		}
		return pid, true, nil
	}
	if bodyProductID > 0 {
		return bodyProductID, true, nil
	}
	if qid := parseQueryInt64Ptr(r, "product_id"); qid != nil {
		if *qid <= 0 {
			return 0, true, fmt.Errorf("无效的 product_id")
		}
		return *qid, true, nil
	}
	return 0, false, nil
}

// handleListStock serves both `GET /api/inventory` and `GET /api/products/{id}/stock`,
// supporting `status=all|available|locked|consumed|expired` (plus legacy `consumed=true|false`)
// and returning status breakdown counts (including `locked`) alongside masked item records.
func (s *Server) handleListStock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	prodID, hasProd, err := resolveStockRouteProductID(r, 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status == "" {
		if consumed := parseQueryBoolPtr(r, "consumed"); consumed != nil {
			if *consumed {
				status = "consumed"
			} else {
				status = "available"
			}
		} else {
			status = "all"
		}
	}
	switch status {
	case "all", "available", "locked", "consumed", "expired":
	default:
		writeError(w, http.StatusBadRequest, "无效的 status 筛选参数（支持 all/available/locked/consumed/expired）")
		return
	}

	batchTag := strings.TrimSpace(r.URL.Query().Get("batch_tag"))
	limit := parseQueryInt(r, "limit", 500)
	if limit <= 0 {
		limit = 500
	}
	if limit > 5000 {
		limit = 5000
	}

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	counts := map[string]int{
		"all":       0,
		"available": 0,
		"locked":    0,
		"consumed":  0,
		"expired":   0,
	}

	// Per-product unlocked available counts (excludes 'locked', 'consumed', 'expired').
	func() {
		cRows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT product_id, COUNT(*)
			FROM inventory_items
			WHERE `+stockUnlockedAvailSQL+` AND `+db.StockUnexpiredCond+`
			GROUP BY product_id
		`, nowStr)
		if qErr != nil {
			slog.Warn("query per-product stock counts failed", "err", qErr)
			return
		}
		defer cRows.Close()
		for cRows.Next() {
			var pid int64
			var cnt int
			if cRows.Scan(&pid, &cnt) == nil {
				counts[strconv.FormatInt(pid, 10)] = cnt
			}
		}
		if rErr := cRows.Err(); rErr != nil {
			slog.Warn("iterate per-product stock count rows failed", "err", rErr)
		}
	}()

	// Status breakdown counts scoped to selected product_id (or global when all products).
	countWhere := ""
	countArgs := []any{nowStr, nowStr}
	if hasProd {
		countWhere = "WHERE product_id = ?"
		countArgs = append(countArgs, prodID)
	}
	var totalCnt, availCnt, lockedCnt, consumedCnt, expiredCnt int
	if qErr := s.Store.Reader().QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN `+stockUnlockedAvailSQL+` AND `+db.StockUnexpiredCond+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+stockLockedSQL+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+stockConsumedSQL+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN consumed_at IS NULL AND COALESCE(status, 'available') NOT IN ('locked', 'consumed') AND (status = 'expired' OR (`+db.StockExpiredCond+`)) THEN 1 ELSE 0 END), 0)
		FROM inventory_items
		`+countWhere,
		countArgs...,
	).Scan(&totalCnt, &availCnt, &lockedCnt, &consumedCnt, &expiredCnt); qErr != nil {
		slog.Warn("query stock status breakdown counts failed", "err", qErr)
	}
	counts["all"] = totalCnt
	counts["available"] = availCnt
	counts["locked"] = lockedCnt
	counts["consumed"] = consumedCnt
	counts["expired"] = expiredCnt

	conds := []string{"1=1"}
	args := []any{}
	if hasProd {
		conds = append(conds, "product_id = ?")
		args = append(args, prodID)
	}
	if batchTag != "" {
		conds = append(conds, "batch_tag = ?")
		args = append(args, batchTag)
	}
	switch status {
	case "available":
		conds = append(conds, stockUnlockedAvailSQL, db.StockUnexpiredCond)
		args = append(args, nowStr)
	case "locked":
		conds = append(conds, stockLockedSQL)
	case "consumed":
		conds = append(conds, stockConsumedSQL)
	case "expired":
		conds = append(conds, "consumed_at IS NULL", "COALESCE(status, 'available') NOT IN ('locked', 'consumed')", "(status = 'expired' OR ("+db.StockExpiredCond+"))")
		args = append(args, nowStr)
	}
	args = append(args, limit)

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, product_id, content, LOWER(TRIM(COALESCE(status, 'available'))),
		       COALESCE(batch_tag, ''), expires_at, order_id, order_no,
		       locked_order_id, COALESCE(locked_order_no, ''), locked_at, lock_expires_at,
		       created_at, consumed_at
		FROM inventory_items
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	items := []stockItemDTO{}
	for rows.Next() {
		var (
			it            stockItemDTO
			content       string
			rawStatus     string
			expiresAt     sql.NullString
			orderID       sql.NullInt64
			orderNo       sql.NullString
			lockedOrderID sql.NullInt64
			lockedOrderNo string
			lockedAt      sql.NullString
			lockExpiresAt sql.NullString
			consumedAt    sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.ProductID, &content, &rawStatus,
			&it.BatchTag, &expiresAt, &orderID, &orderNo,
			&lockedOrderID, &lockedOrderNo, &lockedAt, &lockExpiresAt,
			&it.CreatedAt, &consumedAt,
		); err != nil {
			continue
		}
		it.ContentMasked = maskCardContent(content)
		it.Consumed = (consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "") || rawStatus == "consumed"
		it.Locked = !it.Consumed && rawStatus == "locked"
		it.Expired = !it.Consumed && !it.Locked && (rawStatus == "expired" || db.IsInventoryExpiredAt(expiresAt, nowUTC))
		switch {
		case it.Consumed:
			it.Status = "consumed"
		case it.Locked:
			it.Status = "locked"
		case it.Expired:
			it.Status = "expired"
		default:
			it.Status = "available"
		}
		if orderID.Valid {
			v := orderID.Int64
			it.OrderID = &v
		} else if it.Locked && lockedOrderID.Valid {
			v := lockedOrderID.Int64
			it.OrderID = &v
		}
		if strings.TrimSpace(orderNo.String) != "" {
			it.OrderNo = nullStrPtr(orderNo.String)
		} else if it.Locked && strings.TrimSpace(lockedOrderNo) != "" {
			it.OrderNo = nullStrPtr(lockedOrderNo)
		}
		it.ExpiresAt = nullStrPtr(expiresAt.String)
		it.LockedAt = nullStrPtr(lockedAt.String)
		it.LockExpiresAt = nullStrPtr(lockExpiresAt.String)
		it.ConsumedAt = nullStrPtr(consumedAt.String)
		items = append(items, it)
	}
	if rErr := rows.Err(); rErr != nil {
		writeError(w, http.StatusInternalServerError, rErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"counts": counts,
		"items":  items,
	})
}

// handleBatchImportStock serves both `POST /api/products/{id}/stock` and `POST /api/inventory`.
// It deduplicates both within the uploaded batch and against ALL existing rows of the same
// product_id (available, locked, expired, AND historical consumed rows) by SHA-256 content_hash
// (when skip_duplicates defaults to true), supports optional `expires_at` and `batch_tag`,
// and triggers NotifyStockChange to re-arm alerts.
func (s *Server) handleBatchImportStock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		ProductID      int64    `json:"product_id"`
		Items          []string `json:"items"`
		Lines          []string `json:"lines"`
		Content        string   `json:"content"`
		ExpiresAt      *string  `json:"expires_at"`
		BatchTag       string   `json:"batch_tag"`
		SkipDuplicates *bool    `json:"skip_duplicates"`
		DryRun         bool     `json:"dry_run"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if qDry := parseQueryBoolPtr(r, "dry_run"); qDry != nil && *qDry {
		body.DryRun = true
	}

	productID, hasProd, err := resolveStockRouteProductID(r, body.ProductID)
	if err != nil || !hasProd || productID <= 0 {
		writeError(w, http.StatusBadRequest, "有效的商品 ID (product_id) 必填")
		return
	}
	if _, err := s.ensureProductExists(ctx, productID); err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}

	var expiresAtStr *string
	if body.ExpiresAt != nil && strings.TrimSpace(*body.ExpiresAt) != "" {
		parsedExp, parseErr := db.ParseStockExpiresAt(*body.ExpiresAt)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, parseErr.Error())
			return
		}
		if parsedExp != nil {
			formatted := db.FormatUTCTime(*parsedExp)
			expiresAtStr = &formatted
		}
	}

	batchTag := strings.TrimSpace(body.BatchTag)
	if runes := []rune(batchTag); len(runes) > 120 {
		batchTag = string(runes[:120])
	}

	skipDuplicates := true
	if body.SkipDuplicates != nil {
		skipDuplicates = *body.SkipDuplicates
	}

	rawLines := ExtractStockLines(body.Items, body.Lines, body.Content)
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	// Zero-write dry_run conflict check against intra-batch duplicates and ALL existing rows
	// (available, locked, expired, and historical consumed rows).
	if body.DryRun {
		existingBucketByHash := make(map[string]string)
		bucketRank := func(b string) int {
			switch b {
			case "consumed":
				return 4
			case "locked":
				return 3
			case "available":
				return 2
			case "expired":
				return 1
			default:
				return 0
			}
		}

		avail := 0
		eRows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT content, COALESCE(content_hash, ''), LOWER(TRIM(COALESCE(status, 'available'))), expires_at, consumed_at
			FROM inventory_items
			WHERE product_id = ?
		`, productID)
		if qErr != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("预检既有库存失败: %v", qErr))
			return
		}
		defer eRows.Close()
		for eRows.Next() {
			var (
				econt      string
				ehash      string
				rawStatus  string
				expiresAt  sql.NullString
				consumedAt sql.NullString
			)
			if eRows.Scan(&econt, &ehash, &rawStatus, &expiresAt, &consumedAt) != nil {
				continue
			}
			isConsumed := (consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "") || rawStatus == "consumed"
			isLocked := !isConsumed && rawStatus == "locked"
			isExpired := !isConsumed && !isLocked && (rawStatus == "expired" || db.IsInventoryExpiredAt(expiresAt, nowUTC))

			bucket := "available"
			switch {
			case isConsumed:
				bucket = "consumed"
			case isLocked:
				bucket = "locked"
			case isExpired:
				bucket = "expired"
			default:
				avail++
			}

			h := strings.TrimSpace(ehash)
			if h == "" {
				_, h, _ = NormalizeStockLine(econt)
			}
			if h != "" && bucketRank(bucket) > bucketRank(existingBucketByHash[h]) {
				existingBucketByHash[h] = bucket
			}
		}
		if rErr := eRows.Err(); rErr != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("预检既有库存读取失败: %v", rErr))
			return
		}

		totalLines := 0
		intraDuplicates := 0
		existingAvailConflicts := 0
		existingLockedConflicts := 0
		existingConsumedConflicts := 0
		existingExpiredConflicts := 0
		existingConflicts := 0
		netImportable := 0

		seenInBatch := make(map[string]struct{}, len(rawLines))
		for _, raw := range rawLines {
			_, hash, ok := NormalizeStockLine(raw)
			if !ok {
				continue
			}
			totalLines++
			if skipDuplicates {
				if _, seen := seenInBatch[hash]; seen {
					intraDuplicates++
					continue
				}
				seenInBatch[hash] = struct{}{}
				if bucket, exists := existingBucketByHash[hash]; exists {
					existingConflicts++
					switch bucket {
					case "consumed":
						existingConsumedConflicts++
					case "locked":
						existingLockedConflicts++
					case "expired":
						existingExpiredConflicts++
					default:
						existingAvailConflicts++
					}
					continue
				}
			}
			netImportable++
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                           true,
			"dry_run":                      true,
			"product_id":                   productID,
			"total_lines":                  totalLines,
			"intra_duplicates":             intraDuplicates,
			"existing_available_conflicts": existingAvailConflicts,
			"existing_locked_conflicts":    existingLockedConflicts,
			"existing_consumed_conflicts":  existingConsumedConflicts,
			"existing_expired_conflicts":   existingExpiredConflicts,
			"existing_conflicts":           existingConflicts,
			"net_importable":               netImportable,
			"available":                    avail,
			"available_count":              avail,
		})
		return
	}

	initialStatus := "available"
	if expiresAtStr != nil && db.IsInventoryExpiredAt(sql.NullString{String: *expiresAtStr, Valid: true}, nowUTC) {
		initialStatus = "expired"
	}

	imported := 0
	skippedDuplicates := 0

	if len(rawLines) > 0 {
		tx, err := s.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("开启库存事务失败: %v", err))
			return
		}
		defer func() { _ = tx.Rollback() }()

		existingHashes := make(map[string]struct{})
		if skipDuplicates {
			// Check content_hash across ALL existing rows for product_id (available, locked, expired, AND historical consumed!).
			eRows, err := tx.QueryContext(ctx, `
				SELECT id, content, COALESCE(content_hash, '')
				FROM inventory_items
				WHERE product_id = ?
			`, productID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("查询既有库存失败: %v", err))
				return
			}
			defer eRows.Close()
			type backfillPair struct {
				id   int64
				hash string
			}
			var backfills []backfillPair
			for eRows.Next() {
				var (
					eid   int64
					econt string
					ehash string
				)
				if eRows.Scan(&eid, &econt, &ehash) == nil {
					h := strings.TrimSpace(ehash)
					if h == "" {
						_, h, _ = NormalizeStockLine(econt)
						if h != "" {
							backfills = append(backfills, backfillPair{id: eid, hash: h})
						}
					}
					if h != "" {
						existingHashes[h] = struct{}{}
					}
				}
			}
			if rErr := eRows.Err(); rErr != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("遍历既有库存失败: %v", rErr))
				return
			}
			if closeErr := eRows.Close(); closeErr != nil {
				slog.Warn("close existing stock hash rows failed", "err", closeErr)
			}
			if len(backfills) > 0 {
				bfStmt, pErr := tx.PrepareContext(ctx, `UPDATE inventory_items SET content_hash = ? WHERE id = ?`)
				if pErr != nil {
					writeError(w, http.StatusInternalServerError, fmt.Sprintf("准备回填卡密哈希语句失败: %v", pErr))
					return
				}
				defer bfStmt.Close()
				for _, bf := range backfills {
					if _, uErr := bfStmt.ExecContext(ctx, bf.hash, bf.id); uErr != nil {
						writeError(w, http.StatusInternalServerError, fmt.Sprintf("回填既有卡密哈希失败: %v", uErr))
						return
					}
				}
			}
		}

		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, status, batch_tag, expires_at, order_no, created_at)
			VALUES (?, ?, ?, ?, ?, ?, '', ?)
		`)
		if err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("准备入库语句失败: %v", err))
			return
		}
		defer stmt.Close()

		seenInBatch := make(map[string]struct{}, len(rawLines))
		for _, raw := range rawLines {
			line, hash, ok := NormalizeStockLine(raw)
			if !ok {
				continue
			}
			if skipDuplicates {
				if _, exists := existingHashes[hash]; exists {
					skippedDuplicates++
					continue
				}
				if _, seen := seenInBatch[hash]; seen {
					skippedDuplicates++
					continue
				}
				seenInBatch[hash] = struct{}{}
			}
			if _, err := stmt.ExecContext(ctx, productID, line, hash, initialStatus, batchTag, expiresAtStr, nowStr); err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("写入卡密失败: %v", err))
				return
			}
			imported++
		}

		if err := tx.Commit(); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("提交入库事务失败: %v", err))
			return
		}
	}

	avail := s.countAvailableStock(ctx, productID)
	_ = s.Store.LogAudit(
		ctx,
		actorFromRequest(r),
		"stock.import",
		fmt.Sprintf("商品 #%d 批量入库 %d 条（跳过重复 %d，可用 %d，批次=%s）", productID, imported, skippedDuplicates, avail, batchTag),
	)
	fulfillment.NotifyStockChange(ctx, s.Store, s.NotifySvc, productID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"imported":           imported,
		"added":              imported, // backwards-compatible alias
		"skipped_duplicates": skippedDuplicates,
		"available_count":    avail,
		"available":          avail, // backwards-compatible alias
	})
}

// handleDedupStock serves `POST /api/products/{id}/stock/dedup` (and `/api/inventory/dedup`).
// It scans unlocked unconsumed items for product_id in ascending ID order (after seeding already
// consumed/locked hashes so duplicates of sold/locked cards are also removed), deletes duplicate
// content_hash rows while keeping the earliest ID, and never touches locked or consumed records.
func (s *Server) handleDedupStock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		ProductID int64 `json:"product_id"`
	}
	_ = decodeJSON(r, &body)

	productID, hasProd, err := resolveStockRouteProductID(r, body.ProductID)
	if err != nil || !hasProd || productID <= 0 {
		writeError(w, http.StatusBadRequest, "有效的商品 ID 必填")
		return
	}
	if _, err := s.ensureProductExists(ctx, productID); err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}

	tx, err := s.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, content, COALESCE(content_hash, ''),
		       CASE WHEN consumed_at IS NOT NULL OR LOWER(TRIM(COALESCE(status, ''))) IN ('locked', 'consumed') THEN 1 ELSE 0 END AS is_protected
		FROM inventory_items
		WHERE product_id = ?
		ORDER BY is_protected DESC, id ASC
	`, productID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	seen := make(map[string]int64)
	var dupIDs []int64
	type hashFix struct {
		id   int64
		hash string
	}
	var fixes []hashFix

	for rows.Next() {
		var (
			id          int64
			content     string
			hash        string
			isProtected int
		)
		if err := rows.Scan(&id, &content, &hash, &isProtected); err != nil {
			continue
		}
		h := strings.TrimSpace(hash)
		if h == "" {
			_, h, _ = NormalizeStockLine(content)
			if h != "" {
				fixes = append(fixes, hashFix{id: id, hash: h})
			}
		}
		if h == "" {
			continue
		}
		if _, exists := seen[h]; exists {
			if isProtected == 0 {
				dupIDs = append(dupIDs, id)
			}
		} else {
			seen[h] = id
		}
	}
	if rErr := rows.Err(); rErr != nil {
		writeError(w, http.StatusInternalServerError, rErr.Error())
		return
	}
	if closeErr := rows.Close(); closeErr != nil {
		slog.Warn("close dedup stock rows failed", "err", closeErr)
	}

	if len(fixes) > 0 {
		fixStmt, pErr := tx.PrepareContext(ctx, `UPDATE inventory_items SET content_hash = ? WHERE id = ?`)
		if pErr != nil {
			writeError(w, http.StatusInternalServerError, pErr.Error())
			return
		}
		defer fixStmt.Close()
		for _, f := range fixes {
			if _, uErr := fixStmt.ExecContext(ctx, f.hash, f.id); uErr != nil {
				writeError(w, http.StatusInternalServerError, uErr.Error())
				return
			}
		}
	}

	removed := 0
	const chunkSize = 400
	for start := 0; start < len(dupIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(dupIDs) {
			end = len(dupIDs)
		}
		chunk := dupIDs[start:end]
		placeholders := make([]string, len(chunk))
		delArgs := make([]any, 0, len(chunk)+1)
		delArgs = append(delArgs, productID)
		for i, id := range chunk {
			placeholders[i] = "?"
			delArgs = append(delArgs, id)
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM inventory_items
			WHERE product_id = ?
			  AND consumed_at IS NULL
			  AND LOWER(TRIM(COALESCE(status, 'available'))) NOT IN ('locked', 'consumed')
			  AND id IN (`+strings.Join(placeholders, ",")+`)
		`, delArgs...)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n, _ := res.RowsAffected()
		removed += int(n)
	}

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	avail := s.countAvailableStock(ctx, productID)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "stock.dedup", fmt.Sprintf("商品 #%d 一键去重清理 %d 条重复卡密（剩余可用 %d）", productID, removed, avail))
	fulfillment.NotifyStockChange(ctx, s.Store, s.NotifySvc, productID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"removed":         removed,
		"available_count": avail,
	})
}

// handleExportStock serves `GET /api/products/{id}/stock/export?status=available|consumed|expired|all&format=txt|csv`.
func (s *Server) handleExportStock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	productID, hasProd, err := resolveStockRouteProductID(r, 0)
	if err != nil || !hasProd || productID <= 0 {
		writeError(w, http.StatusBadRequest, "有效的商品 ID 必填")
		return
	}
	skuCode, err := s.ensureProductExists(ctx, productID)
	if err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}

	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status == "" {
		status = "available"
	}
	switch status {
	case "available", "locked", "consumed", "expired", "all":
	default:
		writeError(w, http.StatusBadRequest, "无效的 status 参数（支持 available/locked/consumed/expired/all）")
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "txt"
	}
	if format != "txt" && format != "csv" {
		writeError(w, http.StatusBadRequest, "无效的 format 参数（支持 txt/csv）")
		return
	}

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	conds := []string{"product_id = ?"}
	args := []any{productID}
	switch status {
	case "available":
		conds = append(conds, stockUnlockedAvailSQL, db.StockUnexpiredCond)
		args = append(args, nowStr)
	case "locked":
		conds = append(conds, stockLockedSQL)
	case "consumed":
		conds = append(conds, stockConsumedSQL)
	case "expired":
		conds = append(conds, "consumed_at IS NULL", "COALESCE(status, 'available') NOT IN ('locked', 'consumed')", "(status = 'expired' OR ("+db.StockExpiredCond+"))")
		args = append(args, nowStr)
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, content, LOWER(TRIM(COALESCE(status, 'available'))), COALESCE(batch_tag, ''), COALESCE(expires_at, ''),
		       order_id, COALESCE(order_no, ''), locked_order_id, COALESCE(locked_order_no, ''), created_at, consumed_at
		FROM inventory_items
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id ASC
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	type exportRow struct {
		id              int64
		content         string
		rowStatus       string
		batchTag        string
		expiresAt       string
		consumedOrderID string
		createdAt       string
	}
	var exported []exportRow
	for rows.Next() {
		var (
			er            exportRow
			rawStatus     string
			expRaw        string
			orderID       sql.NullInt64
			orderNo       string
			lockedOrderID sql.NullInt64
			lockedOrderNo string
			consumedAt    sql.NullString
		)
		if err := rows.Scan(&er.id, &er.content, &rawStatus, &er.batchTag, &expRaw, &orderID, &orderNo, &lockedOrderID, &lockedOrderNo, &er.createdAt, &consumedAt); err != nil {
			continue
		}
		er.expiresAt = strings.TrimSpace(expRaw)
		isConsumed := (consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "") || rawStatus == "consumed"
		isLocked := !isConsumed && rawStatus == "locked"
		isExpired := !isConsumed && !isLocked && (rawStatus == "expired" || db.IsInventoryExpiredAt(sql.NullString{String: er.expiresAt, Valid: er.expiresAt != ""}, nowUTC))
		switch {
		case isConsumed:
			er.rowStatus = "consumed"
		case isLocked:
			er.rowStatus = "locked"
		case isExpired:
			er.rowStatus = "expired"
		default:
			er.rowStatus = "available"
		}
		if orderID.Valid && orderID.Int64 > 0 {
			er.consumedOrderID = strconv.FormatInt(orderID.Int64, 10)
		} else if strings.TrimSpace(orderNo) != "" {
			er.consumedOrderID = strings.TrimSpace(orderNo)
		} else if isLocked && lockedOrderID.Valid && lockedOrderID.Int64 > 0 {
			er.consumedOrderID = strconv.FormatInt(lockedOrderID.Int64, 10)
		} else if isLocked && strings.TrimSpace(lockedOrderNo) != "" {
			er.consumedOrderID = strings.TrimSpace(lockedOrderNo)
		}
		exported = append(exported, er)
	}
	if rErr := rows.Err(); rErr != nil {
		writeError(w, http.StatusInternalServerError, rErr.Error())
		return
	}

	_ = s.Store.LogAudit(
		ctx,
		actorFromRequest(r),
		"stock.export",
		fmt.Sprintf("导出商品 #%d (%s) 卡密 %d 条 [status=%s, format=%s]", productID, skuCode, len(exported), status, format),
	)

	safeSKU := strings.Trim(safeFilenameRe.ReplaceAllString(skuCode, "_"), "_")
	if safeSKU == "" {
		safeSKU = strconv.FormatInt(productID, 10)
	}
	filename := fmt.Sprintf("stock_%s_%s_%s.%s", safeSKU, status, nowUTC.Format("20060102"), format)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	if format == "txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		for _, er := range exported {
			_, _ = w.Write([]byte(er.content + "\n"))
		}
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"id", "content", "status", "batch_tag", "expires_at", "consumed_order_id", "created_at"})
	for _, er := range exported {
		_ = cw.Write([]string{
			strconv.FormatInt(er.id, 10),
			er.content,
			er.rowStatus,
			er.batchTag,
			er.expiresAt,
			er.consumedOrderID,
			er.createdAt,
		})
	}
	cw.Flush()
}

// handlePurgeStock serves `POST /api/products/{id}/stock/purge` and `DELETE /api/products/{id}/stock`.
// Supports deleting by `{ ids: int64[] }` or `{ scope: "expired" | "available" }`, preserving
// already-consumed order evidence unless `force_consumed: true` is explicitly specified.
func (s *Server) handlePurgeStock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureStockOpsMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		ProductID     int64   `json:"product_id"`
		IDs           []int64 `json:"ids"`
		Scope         string  `json:"scope"` // expired | available
		ForceConsumed bool    `json:"force_consumed"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	productID, hasProd, err := resolveStockRouteProductID(r, body.ProductID)
	if err != nil || !hasProd || productID <= 0 {
		writeError(w, http.StatusBadRequest, "有效的商品 ID 必填")
		return
	}
	if _, err := s.ensureProductExists(ctx, productID); err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}

	scope := strings.ToLower(strings.TrimSpace(body.Scope))
	if scope == "" {
		scope = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	deleted := 0

	switch {
	case len(body.IDs) > 0:
		const chunkSize = 400
		for start := 0; start < len(body.IDs); start += chunkSize {
			end := start + chunkSize
			if end > len(body.IDs) {
				end = len(body.IDs)
			}
			chunk := body.IDs[start:end]
			placeholders := make([]string, len(chunk))
			delArgs := make([]any, 0, len(chunk)+1)
			delArgs = append(delArgs, productID)
			for i, id := range chunk {
				placeholders[i] = "?"
				delArgs = append(delArgs, id)
			}
			// NEVER allow purging locked in-flight items; also preserve consumed evidence unless explicitly forced.
			consumedGuard := " AND consumed_at IS NULL AND LOWER(TRIM(COALESCE(status, 'available'))) NOT IN ('locked', 'consumed')"
			if body.ForceConsumed {
				consumedGuard = " AND LOWER(TRIM(COALESCE(status, 'available'))) != 'locked'"
			}
			res, err := s.Store.DB.ExecContext(ctx, `
				DELETE FROM inventory_items
				WHERE product_id = ?`+consumedGuard+` AND id IN (`+strings.Join(placeholders, ",")+`)
			`, delArgs...)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			n, _ := res.RowsAffected()
			deleted += int(n)
		}

	case scope == "expired":
		res, err := s.Store.DB.ExecContext(ctx, `
			DELETE FROM inventory_items
			WHERE product_id = ?
			  AND consumed_at IS NULL
			  AND LOWER(TRIM(COALESCE(status, 'available'))) NOT IN ('locked', 'consumed')
			  AND (status = 'expired' OR (`+db.StockExpiredCond+`))`,
			productID, nowStr,
		)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n, _ := res.RowsAffected()
		deleted = int(n)

	case scope == "available":
		res, err := s.Store.DB.ExecContext(ctx, `
			DELETE FROM inventory_items
			WHERE product_id = ? AND `+stockUnlockedAvailSQL+` AND `+db.StockUnexpiredCond,
			productID, nowStr,
		)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n, _ := res.RowsAffected()
		deleted = int(n)

	default:
		writeError(w, http.StatusBadRequest, "请指定要清理的 ids 列表或 scope (expired / available)")
		return
	}

	avail := s.countAvailableStock(ctx, productID)
	_ = s.Store.LogAudit(
		ctx,
		actorFromRequest(r),
		"stock.purge",
		fmt.Sprintf("清理商品 #%d 卡密 %d 条 [scope=%s, ids=%d, 剩余可用=%d]", productID, deleted, scope, len(body.IDs), avail),
	)
	fulfillment.NotifyStockChange(ctx, s.Store, s.NotifySvc, productID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"deleted":         deleted,
		"available_count": avail,
	})
}
