package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// DefaultConfirmNudgeText is the polite default message sent after delivery to gently remind buyers to confirm receipt.
const DefaultConfirmNudgeText = "您好呀～看到宝贝已为您自动发出啦，如果核验使用一切正常，方便的话帮忙点一下【确认收货】哟，有任何使用问题随时留言，祝您使用愉快！"

// ConfirmNudgeResult summarizes the outcome of a confirm-receipt nudge preview or send.
type ConfirmNudgeResult struct {
	OrderID   int64  `json:"order_id"`
	OrderNo   string `json:"order_no"`
	DryRun    bool   `json:"dry_run"`
	Sent      bool   `json:"sent"`
	Message   string `json:"message"`
	NudgeText string `json:"nudge_text"`
}

// Package-level hooks for deterministic unit testing.
var (
	sendTextWithIDFn = func(ctx context.Context, connMgr *xianyu.ConnectionManager, accountDBID int64, convID, receiverID, text string) (string, error) {
		return connMgr.SendTextWithID(ctx, accountDBID, convID, receiverID, text)
	}
	publishItemFn = func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
		return xianyu.PublishItem(ctx, cookie, input, opts)
	}
	unshelveItemFn = func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		return xianyu.UnshelveItem(ctx, cookie, itemID, opts)
	}
	pullCookieCloudFn = func(ctx context.Context, store *db.Store, connMgr *xianyu.ConnectionManager, guard *xianyu.RiskGuard, serverURL, uuidStr, password string) (*xianyu.CookieCloudSyncResult, error) {
		return xianyu.PullFromCookieCloudServer(ctx, store, connMgr, guard, serverURL, uuidStr, password, nil)
	}
	scanImageFileOrURLWithOCRFn = compliance.ScanImageFileOrURLWithOCR
)

// SendOrderConfirmNudge validates an order and sends (or previews when dryRun=true) a polite confirm-receipt reminder via Xianyu IM.
func SendOrderConfirmNudge(
	ctx context.Context,
	store *db.Store,
	connMgr *xianyu.ConnectionManager,
	guard *xianyu.RiskGuard,
	orderID int64,
	customText string,
	dryRun bool,
) (*ConfirmNudgeResult, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("数据库未初始化")
	}
	if orderID <= 0 {
		return nil, fmt.Errorf("无效的订单 ID")
	}

	var (
		ordID      int64
		accountID  int64
		orderNo    string
		itemID     string
		itemTitle  string
		buyerID    string
		buyerNick  string
		convID     string
		status     string
		channel    string
		amountCNY  float64
		quantity   int
		skuSpec    string
		prodName   string
		skuCode    string
		origConvID string
	)
	err := store.Reader().QueryRowContext(ctx, `
		SELECT o.id, o.account_id, o.order_no, COALESCE(o.item_id, ''), COALESCE(o.item_title, ''),
		       COALESCE(o.buyer_id, ''), COALESCE(o.buyer_nick, ''), COALESCE(o.conversation_id, ''),
		       COALESCE(o.status, ''), COALESCE(o.channel, ''), COALESCE(o.amount, 0),
		       COALESCE(o.quantity, 1), COALESCE(o.sku_spec, ''),
		       COALESCE(p.name, ''), COALESCE(p.sku_code, '')
		FROM orders o
		LEFT JOIN products p ON p.id = o.product_id
		WHERE o.id = ?
	`, orderID).Scan(
		&ordID, &accountID, &orderNo, &itemID, &itemTitle,
		&buyerID, &buyerNick, &convID, &status, &channel, &amountCNY,
		&quantity, &skuSpec, &prodName, &skuCode,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("订单不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("查询订单失败: %w", err)
	}

	if ch := strings.TrimSpace(channel); ch != "" && !strings.EqualFold(ch, "xianyu") {
		return nil, fmt.Errorf("仅支持闲鱼渠道订单发送确认收货提醒（当前渠道: %s）", ch)
	}
	if !strings.EqualFold(strings.TrimSpace(status), "shipped") {
		return nil, fmt.Errorf("仅已发货（shipped）订单可发送确认收货提醒，当前状态: %s", status)
	}

	origConvID = strings.TrimSpace(convID)
	convID, buyerID = resolveOrderConversation(ctx, store, accountID, orderNo, origConvID, strings.TrimSpace(buyerID))

	nudgeText := strings.TrimSpace(customText)
	if nudgeText == "" {
		if raw, found, gErr := store.GetSetting(ctx, "confirm_nudge_text", ""); gErr == nil && found && strings.TrimSpace(raw) != "" {
			nudgeText = strings.TrimSpace(raw)
		}
	}
	if nudgeText == "" {
		nudgeText = DefaultConfirmNudgeText
	}
	nudgeText = db.RenderOrderPlaceholders(nudgeText, db.OrderTemplateVars{
		OrderNo:     orderNo,
		BuyerID:     buyerID,
		BuyerNick:   buyerNick,
		ItemID:      itemID,
		ItemTitle:   itemTitle,
		AmountCNY:   amountCNY,
		Quantity:    quantity,
		ProductName: prodName,
		SKUCode:     skuCode,
		SKUSpec:     skuSpec,
	})

	if dryRun {
		return &ConfirmNudgeResult{
			OrderID:   ordID,
			OrderNo:   orderNo,
			DryRun:    true,
			Sent:      false,
			Message:   "确认收货提醒预览成功",
			NudgeText: nudgeText,
		}, nil
	}

	if connMgr == nil {
		return nil, fmt.Errorf("IM 连接管理器未启动")
	}
	if convID == "" {
		return nil, fmt.Errorf("未找到订单 %s 对应的买家会话，请先同步聊天记录", orderNo)
	}
	if guard != nil {
		if err := guard.EnforceAccountRateLimit(ctx, accountID, 2*time.Second); err != nil {
			return nil, err
		}
	}

	nudgeStart := time.Now()
	serverMsgID, err := sendTextWithIDFn(ctx, connMgr, accountID, convID, buyerID, nudgeText)
	if err != nil {
		return nil, fmt.Errorf("发送确认收货提醒失败: %w", err)
	}
	nudgeDurMs := time.Since(nudgeStart).Milliseconds()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	if origConvID == "" && convID != "" {
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE orders SET nudge_sent_at = ?, conversation_id = ?, updated_at = ? WHERE id = ?
		`, nowStr, convID, nowStr, ordID); uErr != nil {
			return nil, fmt.Errorf("持久化确认收货提醒时间失败: %w", uErr)
		}
	} else {
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE orders SET nudge_sent_at = ?, updated_at = ? WHERE id = ?
		`, nowStr, nowStr, ordID); uErr != nil {
			return nil, fmt.Errorf("持久化确认收货提醒时间失败: %w", uErr)
		}
	}

	senderID := "me"
	senderNick := ""
	if qErr := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(account_id, ''), COALESCE(nickname, '') FROM accounts WHERE id = ?`, accountID).Scan(&senderID, &senderNick); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
		slog.Warn("lookup account nick for confirm nudge warning", "account_id", accountID, "error", qErr)
	}
	if strings.TrimSpace(senderID) == "" {
		senderID = "me"
	}

	extID := strings.TrimSpace(serverMsgID)
	if extID == "" {
		extID = fmt.Sprintf("nudge-%d-%d", ordID, nowUTC.UnixNano())
	}
	msgRes, msgErr := store.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO messages
		(account_id, external_id, conversation_id, sender_id, sender_nick, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, platform_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'out', ?, 1, ?, 'text', 'auto', '{"kind":"confirm_nudge"}', 0)
	`, accountID, extID, convID, senderID, senderNick, buyerNick, itemID, nudgeText, nowStr)
	if msgErr != nil {
		slog.Warn("persist confirm nudge message failed", "order_id", ordID, "error", msgErr)
	}
	msgInc := 0
	if msgRes != nil {
		if n, aErr := msgRes.RowsAffected(); aErr == nil && n > 0 {
			msgInc = 1
		}
	}
	if _, cErr := store.DB.ExecContext(ctx, `
		UPDATE chat_conversations
		SET last_message = ?, last_message_at = ?, last_message_direction = 'out',
		    message_count = message_count + ?, updated_at = ?
		WHERE account_id = ? AND conversation_id = ?
	`, nudgeText, nowStr, msgInc, nowStr, accountID, convID); cErr != nil {
		slog.Warn("update chat_conversations after confirm nudge failed", "order_id", ordID, "error", cErr)
	}
	if logErr := store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:      ordID,
		OrderNo:      orderNo,
		SKUKey:       skuCode,
		EventType:    db.OrderEventNudgeSent,
		Stage:        "post_sale",
		Actor:        "scheduler",
		Status:       "ok",
		DurationMs:   nudgeDurMs,
		Summary:      "已向买家发送温和确认收货提醒",
		MetadataJSON: fmt.Sprintf(`{"conversation_id":%q}`, convID),
	}); logErr != nil {
		slog.Warn("append NUDGE_SENT order log failed", "order_id", ordID, "error", logErr)
	}

	return &ConfirmNudgeResult{
		OrderID:   ordID,
		OrderNo:   orderNo,
		DryRun:    false,
		Sent:      true,
		Message:   "确认收货提醒已发送",
		NudgeText: nudgeText,
	}, nil
}

func resolveOrderConversation(ctx context.Context, store *db.Store, accountID int64, orderNo, convID, buyerID string) (string, string) {
	rdb := store.Reader()
	if convID == "" && orderNo != "" {
		var c, b string
		if rdb.QueryRowContext(ctx, `
			SELECT COALESCE(conversation_id, ''), COALESCE(buyer_id, '')
			FROM chat_conversations
			WHERE account_id = ? AND order_no = ? AND TRIM(conversation_id) != ''
			ORDER BY updated_at DESC LIMIT 1
		`, accountID, orderNo).Scan(&c, &b) == nil {
			convID = strings.TrimSpace(c)
			if buyerID == "" {
				buyerID = strings.TrimSpace(b)
			}
		}
	}
	if convID == "" && buyerID != "" {
		var c string
		if rdb.QueryRowContext(ctx, `
			SELECT COALESCE(conversation_id, '')
			FROM chat_conversations
			WHERE account_id = ? AND buyer_id = ? AND TRIM(conversation_id) != ''
			ORDER BY updated_at DESC LIMIT 1
		`, accountID, buyerID).Scan(&c) == nil {
			convID = strings.TrimSpace(c)
		}
	}
	if convID == "" && buyerID != "" {
		var c string
		if rdb.QueryRowContext(ctx, `
			SELECT COALESCE(conversation_id, '')
			FROM messages
			WHERE account_id = ? AND sender_id = ? AND TRIM(conversation_id) != ''
			ORDER BY id DESC LIMIT 1
		`, accountID, buyerID).Scan(&c) == nil {
			convID = strings.TrimSpace(c)
		}
	}
	if buyerID == "" && convID != "" {
		var b string
		if rdb.QueryRowContext(ctx, `
			SELECT COALESCE(buyer_id, '')
			FROM chat_conversations
			WHERE account_id = ? AND conversation_id = ?
			LIMIT 1
		`, accountID, convID).Scan(&b) == nil {
			buyerID = strings.TrimSpace(b)
		}
	}
	return convID, buyerID
}

// pickRateTemplate selects a natural rating template from a `|` or newline-delimited list.
func pickRateTemplate(raw string) string {
	const fallback = "交易顺利，感谢支持，祝您使用愉快！"
	cleaned := strings.ReplaceAll(raw, "\r\n", "\n")
	parts := strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == '|' || r == '\n'
	})
	var templates []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			templates = append(templates, t)
		}
	}
	if len(templates) == 0 {
		return fallback
	}
	if len(templates) == 1 {
		return templates[0]
	}
	return templates[rand.IntN(len(templates))]
}

type scheduledListingRow struct {
	id             int64
	productID      sql.NullInt64
	accountID      int64
	title          string
	description    string
	price          float64
	quantity       int
	categoryID     string
	categoryName   string
	addressJSON    string
	imagePaths     string
	videoPath      sql.NullString
	shippingMethod string
	sourceItemID   string
	scheduledAt    string
	cookie         string
}

// runScheduledRelists publishes due `status='scheduled'` listings (limit 5), unshelves `source_item_id`
// when present, upserts the new `platform_items` row bound to `product_id`, and marks `listings.status='published'`.
func (s *Scheduler) runScheduledRelists(ctx context.Context) int {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0
	}
	nowUTC := db.NowUTC()
	due, err := func() ([]scheduledListingRow, error) {
		rows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT l.id, l.product_id, l.account_id, l.title, l.description, l.price, l.quantity,
			       COALESCE(l.category_id, ''), COALESCE(l.category_name, ''),
			       COALESCE(l.address_json, '{}'), COALESCE(l.image_paths, '[]'), l.video_path,
			       COALESCE(l.shipping_method, 'none'), COALESCE(l.source_item_id, ''),
			       l.scheduled_at, a.cookie
			FROM listings l
			JOIN accounts a ON a.id = l.account_id
			WHERE LOWER(l.status) = 'scheduled'
			  AND l.scheduled_at IS NOT NULL
			  AND TRIM(l.scheduled_at) != ''
			  AND a.enabled = 1
			  AND TRIM(a.cookie) != ''
			ORDER BY l.scheduled_at ASC
			LIMIT 50
		`)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()

		var list []scheduledListingRow
		for rows.Next() {
			var r scheduledListingRow
			if scanErr := rows.Scan(
				&r.id, &r.productID, &r.accountID, &r.title, &r.description, &r.price, &r.quantity,
				&r.categoryID, &r.categoryName, &r.addressJSON, &r.imagePaths, &r.videoPath,
				&r.shippingMethod, &r.sourceItemID, &r.scheduledAt, &r.cookie,
			); scanErr != nil {
				continue
			}
			if opened, decErr := s.Store.OpenCookie(r.cookie); decErr == nil {
				r.cookie = opened
			} else {
				slog.Warn("scheduler decrypt account cookie failed", "account_id", r.accountID, "error", decErr)
				continue
			}
			schedTime, pErr := db.ParseUTCTime(r.scheduledAt)
			if pErr != nil || schedTime.After(nowUTC) {
				continue
			}
			list = append(list, r)
			if len(list) >= 5 {
				break
			}
		}
		return list, rows.Err()
	}()
	if err != nil {
		slog.Warn("scheduler query scheduled listings failed", "error", err)
		return 0
	}

	staticRoot := ""
	var fallbackAI compliance.ImageOCRFallbackAI
	if s.Cfg != nil {
		staticRoot = s.Cfg.DataDir
		fallbackAI = compliance.ImageOCRFallbackAI{
			BaseURL:  s.Cfg.AIBaseURL,
			APIKey:   s.Cfg.AIAPIKey,
			Model:    s.Cfg.AIModel,
			ProxyURL: s.Cfg.AIProxyURL,
		}
	}
	ocrCfg := compliance.LoadImageOCRConfig(ctx, s.Store, fallbackAI)

	published := 0
scheduledLoop:
	for idx, l := range due {
		if ctx.Err() != nil {
			break
		}
		if s.RiskGuard != nil {
			if err := s.RiskGuard.EnforceAccountRateLimit(ctx, l.accountID, 2*time.Second); err != nil {
				slog.Warn("scheduler scheduled relist skipped by risk guard", "listing_id", l.id, "account_id", l.accountID, "error", err)
				continue
			}
		}

		var imgPaths []string
		if strings.TrimSpace(l.imagePaths) != "" {
			if jErr := json.Unmarshal([]byte(l.imagePaths), &imgPaths); jErr != nil {
				slog.Warn("scheduler unmarshal listing image_paths warning", "listing_id", l.id, "error", jErr)
			}
		}
		var addr map[string]any
		if strings.TrimSpace(l.addressJSON) != "" {
			if jErr := json.Unmarshal([]byte(l.addressJSON), &addr); jErr != nil {
				slog.Warn("scheduler unmarshal listing address_json warning", "listing_id", l.id, "error", jErr)
			}
		}
		var videos []xianyu.VideoUploadInput
		if l.videoPath.Valid && strings.TrimSpace(l.videoPath.String) != "" {
			videos = append(videos, xianyu.VideoUploadInput{Path: strings.TrimSpace(l.videoPath.String)})
		}
		qty := l.quantity
		if qty <= 0 {
			qty = 1
		}

		// Pre-publish OCR compliance gate (fail-closed when image_ocr_enabled == true)
		// BEFORE claiming the listing or calling publishItemFn.
		if ocrCfg.Enabled {
			failOCR := func(reason string) {
				cleanReason := strings.TrimSpace(reason)
				if cleanReason == "" {
					cleanReason = "未通过主图 OCR 合规扫描"
				}
				errMsg := "主图 OCR 合规拦截：" + cleanReason
				nowStr := db.FormatUTCTime(db.NowUTC())
				if _, uErr := s.Store.DB.ExecContext(ctx, `
					UPDATE listings SET status = 'failed', last_error = ?, updated_at = ?
					WHERE id = ? AND LOWER(status) = 'scheduled'
				`, errMsg, nowStr, l.id); uErr != nil {
					slog.Warn("scheduler mark OCR-blocked listing failed write error", "listing_id", l.id, "account_id", l.accountID, "error", uErr)
				}
				slog.Warn("scheduler scheduled relist blocked by image OCR", "listing_id", l.id, "account_id", l.accountID, "reason", cleanReason)
			}
			if !ocrCfg.IsConfigured() {
				failOCR("已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口")
				continue scheduledLoop
			}
			for _, imgPath := range imgPaths {
				ocrRes, ocrErr := scanImageFileOrURLWithOCRFn(ctx, s.Store, ocrCfg, staticRoot, imgPath)
				if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
					reason := strings.TrimSpace(ocrRes.Reason)
					if reason == "" && ocrErr != nil {
						reason = ocrErr.Error()
					}
					failOCR(reason)
					continue scheduledLoop
				}
			}
		}

		// Atomically claim the scheduled listing (scheduled -> publishing) before calling
		// upstream publish API so overlapping ticks or retries never double-publish.
		claimAt := db.FormatUTCTime(db.NowUTC())
		claimRes, claimErr := s.Store.DB.ExecContext(ctx, `
			UPDATE listings
			SET status = 'publishing', updated_at = ?
			WHERE id = ? AND LOWER(status) = 'scheduled'
		`, claimAt, l.id)
		if claimErr != nil {
			slog.Warn("scheduler claim scheduled listing failed", "listing_id", l.id, "account_id", l.accountID, "error", claimErr)
			continue
		}
		if n, aErr := claimRes.RowsAffected(); aErr != nil || n == 0 {
			continue
		}

		pubRes := publishItemFn(ctx, l.cookie, xianyu.PublishInput{
			Title:          l.title,
			Description:    l.description,
			PriceCNY:       l.price,
			Quantity:       qty,
			CategoryID:     l.categoryID,
			CategoryName:   l.categoryName,
			ShippingMethod: l.shippingMethod,
			Address:        addr,
			ImagePaths:     imgPaths,
			Videos:         videos,
			StaticRoot:     staticRoot,
		}, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, l.accountID),
		})

		// Use a detached short-timeout context for persisting publish outcome so a tick
		// cancellation after upstream publish succeeded never leaves the DB out of sync.
		persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		nowStr := db.FormatUTCTime(db.NowUTC())
		if pubRes == nil || !pubRes.Success || strings.TrimSpace(pubRes.ItemID) == "" {
			errMsg := "发布失败"
			if pubRes != nil && strings.TrimSpace(pubRes.Message) != "" {
				errMsg = pubRes.Message
			}
			if _, uErr := s.Store.DB.ExecContext(persistCtx, `
				UPDATE listings SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ?
			`, errMsg, nowStr, l.id); uErr != nil {
				slog.Warn("scheduler mark listing failed write error", "listing_id", l.id, "account_id", l.accountID, "error", uErr)
			}
			persistCancel()
			slog.Warn("scheduler scheduled relist failed", "listing_id", l.id, "account_id", l.accountID, "reason", errMsg)
			continue
		}

		newItemID := strings.TrimSpace(pubRes.ItemID)
		finalQty := pubRes.EffectiveQuantity
		if finalQty <= 0 {
			finalQty = qty
		}

		// Atomically unshelve old item ONLY after new item succeeded
		newRelistRound := 0
		if srcID := strings.TrimSpace(l.sourceItemID); srcID != "" {
			var srcRound int
			if qErr := s.Store.Reader().QueryRowContext(persistCtx, `
				SELECT COALESCE(relist_round, 0) FROM platform_items
				WHERE account_id = ? AND item_id = ?
				LIMIT 1
			`, l.accountID, srcID).Scan(&srcRound); qErr == nil {
				newRelistRound = srcRound + 1
			} else {
				newRelistRound = 1
			}

			uRes := unshelveItemFn(persistCtx, l.cookie, srcID, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, l.accountID),
			})
			if uRes != nil && uRes.Success {
				if _, uErr := s.Store.DB.ExecContext(persistCtx, `
					UPDATE platform_items
					SET status = 'offline', relisted_item_id = ?, updated_at = ?
					WHERE account_id = ? AND item_id = ?
				`, newItemID, nowStr, l.accountID, srcID); uErr != nil {
					slog.Warn("scheduler update old platform_item offline error", "item_id", srcID, "account_id", l.accountID, "error", uErr)
				}
			} else {
				if _, uErr := s.Store.DB.ExecContext(persistCtx, `
					UPDATE platform_items
					SET relisted_item_id = ?, updated_at = ?
					WHERE account_id = ? AND item_id = ?
				`, newItemID, nowStr, l.accountID, srcID); uErr != nil {
					slog.Warn("scheduler update old platform_item relisted_item_id error", "item_id", srcID, "account_id", l.accountID, "error", uErr)
				}
			}
		}

		var prodIDVal any
		if l.productID.Valid {
			prodIDVal = l.productID.Int64
		}
		if _, iErr := s.Store.DB.ExecContext(persistCtx, `
			INSERT INTO platform_items (
				account_id, product_id, item_id, title, description, price_cny, quantity,
				status, category_id, relist_round, synced_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 'online', ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, item_id) DO UPDATE SET
				product_id = COALESCE(excluded.product_id, platform_items.product_id),
				title = excluded.title,
				description = excluded.description,
				price_cny = excluded.price_cny,
				quantity = excluded.quantity,
				status = 'online',
				category_id = CASE WHEN excluded.category_id != '' THEN excluded.category_id ELSE platform_items.category_id END,
				relist_round = MAX(platform_items.relist_round, excluded.relist_round),
				synced_at = excluded.synced_at,
				updated_at = excluded.updated_at
		`, l.accountID, prodIDVal, newItemID, l.title, l.description, l.price, finalQty,
			l.categoryID, newRelistRound, nowStr, nowStr, nowStr); iErr != nil {
			slog.Warn("scheduler upsert new platform_item error", "item_id", newItemID, "account_id", l.accountID, "error", iErr)
		}

		if _, uErr := s.Store.DB.ExecContext(persistCtx, `
			UPDATE listings
			SET status = 'published', item_id = ?, quantity = ?, published_at = ?, last_error = '', updated_at = ?
			WHERE id = ?
		`, newItemID, finalQty, nowStr, nowStr, l.id); uErr != nil {
			slog.Warn("scheduler mark listing published error", "listing_id", l.id, "account_id", l.accountID, "error", uErr)
		}
		persistCancel()

		published++
		if idx < len(due)-1 {
			if !sleepJitter(ctx, 2*time.Second, 5*time.Second) {
				break
			}
		}
	}
	return published
}

// runAutoConfirmNudge sends daytime (10:00–20:59 CST) gentle confirm-receipt nudges to up to 5 eligible shipped orders.
func (s *Scheduler) runAutoConfirmNudge(ctx context.Context, nowCST time.Time) int {
	if s == nil || s.Store == nil || s.Store.DB == nil || s.ConnMgr == nil {
		return 0
	}
	if raw, found, gErr := s.Store.GetSetting(ctx, "confirm_nudge_enabled", ""); gErr != nil {
		slog.Warn("scheduler read confirm_nudge_enabled failed (fail-closed)", "error", gErr)
		return 0
	} else if found {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "false" || v == "0" || v == "no" || v == "off" {
			return 0
		}
	}
	if nowCST.Hour() < 10 || nowCST.Hour() > 20 {
		return 0
	}

	nudgeHours := 24
	if raw, found, gErr := s.Store.GetSetting(ctx, "confirm_nudge_hours", ""); gErr != nil {
		slog.Warn("scheduler read confirm_nudge_hours failed", "error", gErr)
	} else if found {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 1 && n <= 95 {
			nudgeHours = n
		}
	}

	nowUTC := db.NowUTC()
	minAge := time.Duration(nudgeHours) * time.Hour
	maxAge := 96 * time.Hour
	inboundCutoff := nowUTC.Add(-2 * time.Hour)

	type nudgeCand struct {
		orderID   int64
		accountID int64
		orderNo   string
		convID    string
	}
	rawCandidates, err := func() ([]nudgeCand, error) {
		rows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT o.id, o.account_id, o.order_no, COALESCE(o.conversation_id, ''),
			       COALESCE(o.shipped_at, o.updated_at, '')
			FROM orders o
			JOIN accounts a ON a.id = o.account_id
			WHERE LOWER(o.status) = 'shipped'
			  AND o.is_history = 0
			  AND LOWER(COALESCE(o.source, '')) != 'history'
			  AND COALESCE(NULLIF(o.channel, ''), 'xianyu') = 'xianyu'
			  AND o.nudge_sent_at IS NULL
			  AND a.enabled = 1
			  AND TRIM(a.cookie) != ''
			  AND EXISTS (SELECT 1 FROM fulfillments f WHERE f.order_id = o.id AND f.status = 'delivered')
			ORDER BY o.id ASC
			LIMIT 30
		`)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()

		var list []nudgeCand
		for rows.Next() {
			var (
				c          nudgeCand
				shippedRaw string
			)
			if rows.Scan(&c.orderID, &c.accountID, &c.orderNo, &c.convID, &shippedRaw) != nil {
				continue
			}
			shippedAt, pErr := db.ParseUTCTime(shippedRaw)
			if pErr != nil {
				continue
			}
			age := nowUTC.Sub(shippedAt)
			if age < minAge || age > maxAge {
				continue
			}
			list = append(list, c)
		}
		return list, rows.Err()
	}()
	if err != nil {
		slog.Warn("scheduler query confirm nudge candidates failed", "error", err)
		return 0
	}

	var candidates []nudgeCand
	for _, c := range rawCandidates {
		if c.convID != "" && hasRecentInboundMessage(ctx, s.Store, c.accountID, c.convID, inboundCutoff) {
			continue
		}
		candidates = append(candidates, c)
		if len(candidates) >= 5 {
			break
		}
	}

	sent := 0
	for idx, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		nudgeStart := time.Now()
		res, nErr := SendOrderConfirmNudge(ctx, s.Store, s.ConnMgr, s.RiskGuard, c.orderID, "", false)
		durMs := time.Since(nudgeStart).Milliseconds()
		if nErr != nil {
			slog.Warn("scheduler auto confirm nudge failed",
				"order_no", c.orderNo,
				"account_id", c.accountID,
				"duration_ms", durMs,
				"error", nErr,
			)
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				TaskType:   "confirm_nudge",
				AccountID:  c.accountID,
				TargetID:   c.orderNo,
				Status:     "failed",
				Message:    nErr.Error(),
				DurationMs: durMs,
			})
		} else if res != nil && res.Sent {
			sent++
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				TaskType:   "confirm_nudge",
				AccountID:  c.accountID,
				TargetID:   c.orderNo,
				Status:     "success",
				Message:    "已发送确认收货提醒",
				DurationMs: durMs,
			})
		}
		if idx < len(candidates)-1 {
			if !sleepJitter(ctx, 3*time.Second, 6*time.Second) {
				break
			}
		}
	}
	return sent
}

func hasRecentInboundMessage(ctx context.Context, store *db.Store, accountID int64, convID string, cutoff time.Time) bool {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT created_at FROM messages
		WHERE account_id = ? AND conversation_id = ? AND LOWER(direction) = 'in'
		ORDER BY id DESC LIMIT 5
	`, accountID, convID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) == nil {
			if t, pErr := db.ParseUTCTime(raw); pErr == nil && !t.Before(cutoff) {
				return true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false
	}
	return false
}

// tryCookieCloudAutoHeal attempts a one-shot CookieCloud server pull when keep-alive detects session expiry or risk block.
func (s *Scheduler) tryCookieCloudAutoHeal(ctx context.Context) bool {
	if s == nil || s.Store == nil {
		return false
	}
	enabledRaw, found, gErr := s.Store.GetSetting(ctx, "cookiecloud_enabled", "")
	if gErr != nil {
		slog.Warn("scheduler read cookiecloud_enabled failed (fail-closed)", "error", gErr)
		return false
	}
	if !found || !strings.EqualFold(strings.TrimSpace(enabledRaw), "true") {
		return false
	}
	ccURL, _, urlErr := s.Store.GetSetting(ctx, "cookiecloud_url", "")
	if urlErr != nil {
		slog.Warn("scheduler read cookiecloud_url failed", "error", urlErr)
		return false
	}
	ccUUID, _, uuidErr := s.Store.GetSetting(ctx, "cookiecloud_uuid", "")
	if uuidErr != nil {
		slog.Warn("scheduler read cookiecloud_uuid failed", "error", uuidErr)
		return false
	}
	ccPass, _, passErr := s.Store.GetSetting(ctx, "cookiecloud_password", "")
	if passErr != nil {
		slog.Warn("scheduler read cookiecloud_password failed", "error", passErr)
		return false
	}
	ccURL = strings.TrimSpace(ccURL)
	ccUUID = strings.TrimSpace(ccUUID)
	ccPass = strings.TrimSpace(ccPass)
	if ccURL == "" || ccUUID == "" || ccPass == "" {
		return false
	}

	ccStart := time.Now()
	ccCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := pullCookieCloudFn(ccCtx, s.Store, s.ConnMgr, s.RiskGuard, ccURL, ccUUID, ccPass)
	if err != nil {
		slog.Warn("scheduler cookiecloud auto-heal failed", "duration_ms", time.Since(ccStart).Milliseconds(), "error", err)
		return false
	}
	if res != nil && res.Success {
		slog.Info("scheduler cookiecloud auto-heal succeeded",
			"account_id", res.AccountID,
			"cookies_merged", res.CookiesMerged,
			"duration_ms", time.Since(ccStart).Milliseconds(),
		)
		return true
	}
	return false
}
