package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"log/slog"
	"strings"
	"sync"
	"time"
)

var recentCompletedRecheck sync.Map // map[string]time.Time (order_no -> last recheck time)

// SyncAccountSellerOrders performs multi-tab, multi-page, and multi-source seller order
// discovery & hydration for an account, strictly enforcing is_history / source="history"
// redlines so historical/backfilled orders NEVER trigger auto-fulfillment.
func SyncAccountSellerOrders(
	ctx context.Context,
	store *db.Store,
	connMgr *ConnectionManager,
	guard *RiskGuard,
	accountDBID int64,
	fullHistory bool,
	opts *MTOPOptions,
) (fetched int, inserted int, autoFulfillCandidates []*db.Order, err error) {
	if store == nil || store.DB == nil {
		return 0, 0, nil, fmt.Errorf("store is nil")
	}

	var cookie, accountKey string
	if qErr := store.Reader().QueryRowContext(ctx, `SELECT cookie, account_id FROM accounts WHERE id = ?`, accountDBID).Scan(&cookie, &accountKey); qErr != nil {
		return 0, 0, nil, fmt.Errorf("account %d not found: %w", accountDBID, qErr)
	}
	if opened, decErr := store.OpenCookie(cookie); decErr != nil {
		return 0, 0, nil, fmt.Errorf("decrypt account %d cookie: %w", accountDBID, decErr)
	} else {
		cookie = opened
	}
	if strings.TrimSpace(cookie) == "" {
		return 0, 0, nil, fmt.Errorf("account %d has empty cookie", accountDBID)
	}
	if guard != nil {
		if rlErr := guard.EnforceAccountReadRateLimit(ctx, accountDBID, 0); rlErr != nil {
			return 0, 0, nil, rlErr
		}
	}

	currentCookie := cookie
	dbCookieUpdater := MakeCookieUpdater(store, accountDBID)
	mtopOpts := cloneMTOPOptions(opts, func(c context.Context, nc string) error {
		currentCookie = nc
		if dbCookieUpdater != nil {
			if err := dbCookieUpdater(c, nc); err != nil {
				slog.Error("persist refreshed cookie during order sync failed", "account_id", accountDBID, "err", err)
			}
		}
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(c, nc)
		}
		return nil
	})
	mtopOpts.RiskGuard = guard
	mtopOpts.AccountDBID = accountDBID
	mtopOpts.IsWrite = false

	sellerUID := firstNonEmpty(strings.TrimSpace(accountKey), ExtractAccountID(currentCookie))
	myIDs := make(map[string]bool)
	if sellerUID != "" {
		myIDs[sellerUID] = true
	}
	if extUID := ExtractAccountID(currentCookie); extUID != "" {
		myIDs[extUID] = true
	}

	myItemIDs := make(map[string]bool)
	var soldItemsCount int
	rdb := store.Reader()
	func() {
		iRows, iErr := rdb.QueryContext(ctx, `SELECT item_id, LOWER(status) FROM platform_items WHERE account_id = ?`, accountDBID)
		if iErr != nil {
			return
		}
		defer iRows.Close()
		for iRows.Next() {
			var iid, st string
			if iRows.Scan(&iid, &st) == nil {
				if cleanIID := strings.TrimSpace(iid); cleanIID != "" {
					myItemIDs[cleanIID] = true
				}
				if st == "sold" {
					soldItemsCount++
				}
			}
		}
		if rErr := iRows.Err(); rErr != nil {
			slog.Warn("iterate platform_items during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	var localOrdersCount int
	if cErr := rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE account_id = ?`, accountDBID).Scan(&localOrdersCount); cErr != nil {
		slog.Warn("count local orders before sync failed", "account_id", accountDBID, "err", cErr)
	}

	// 1. Multi-tab FetchMerchantSoldPage
	byOrderNo := make(map[string]OrderNode)
	mergeIntoByOrderNo := func(nodes []OrderNode) {
		for _, ord := range nodes {
			if ord.OrderNo == "" || !ord.IsSeller {
				continue
			}
			if existing, ok := byOrderNo[ord.OrderNo]; ok {
				byOrderNo[ord.OrderNo] = mergeOrderNodes(existing, ord)
			} else {
				byOrderNo[ord.OrderNo] = ord
			}
		}
	}

	maxPages := 2
	if fullHistory {
		maxPages = 15
	}
	riskStopped := false
	for page := 1; page <= maxPages; page++ {
		if ctx.Err() != nil {
			break
		}
		res := FetchMerchantSoldPage(ctx, currentCookie, "ALL", page, 20, nil, mtopOpts)
		if !res.Success {
			if res.RiskControl || res.SessionExpired {
				riskStopped = true
				if guard != nil && res.RiskControl {
					guard.OpenCircuit(accountDBID)
				}
			}
			break
		}
		mergeIntoByOrderNo(res.Orders)
		if !res.HasMore {
			break
		}
	}

	if !riskStopped && ctx.Err() == nil {
		for _, tab := range []string{"NOT_PAY", "NOT_SHIP", "SHIPPED", "NOT_RATE", "REFUND"} {
			if ctx.Err() != nil {
				break
			}
			res := FetchMerchantSoldPage(ctx, currentCookie, tab, 1, 20, nil, mtopOpts)
			if !res.Success {
				if res.RiskControl || res.SessionExpired {
					riskStopped = true
					if guard != nil && res.RiskControl {
						guard.OpenCircuit(accountDBID)
					}
					break
				}
				continue
			}
			mergeIntoByOrderNo(res.Orders)
		}
	}

	// 2. Multi-source C2C Seller Order Discovery
	convMap := make(map[string]string)
	addCandidate := func(orderNo, convID string) {
		cleanNo := strings.TrimSpace(orderNo)
		if len(cleanNo) < 10 || !isAllDigits(cleanNo) {
			return
		}
		cleanCID := stripGoofishDomain(convID)
		if prev, exists := convMap[cleanNo]; !exists || (prev == "" && cleanCID != "") {
			convMap[cleanNo] = cleanCID
		}
	}
	extractIDsFromText := func(text, convID string) {
		if text == "" {
			return
		}
		for _, pat := range orderIDPatterns {
			for _, m := range pat.FindAllStringSubmatch(text, -1) {
				if len(m) >= 2 && m[1] != "" {
					addCandidate(m[1], convID)
				}
			}
		}
	}

	// Source A: Local SQLite chat_conversations & messages
	func() {
		cRows, cErr := rdb.QueryContext(ctx, `
			SELECT conversation_id, order_no FROM chat_conversations
			WHERE account_id = ? AND role != 'buyer' AND TRIM(order_no) != ''
		`, accountDBID)
		if cErr != nil {
			return
		}
		defer cRows.Close()
		for cRows.Next() {
			var cid, ono string
			if cRows.Scan(&cid, &ono) == nil {
				addCandidate(ono, cid)
			}
		}
		if rErr := cRows.Err(); rErr != nil {
			slog.Warn("iterate chat_conversations during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()
	func() {
		mRows, mErr := rdb.QueryContext(ctx, `
			SELECT m.conversation_id, m.payload_json, m.content
			FROM messages m
			JOIN chat_conversations c ON c.account_id = m.account_id AND c.conversation_id = m.conversation_id
			WHERE m.account_id = ? AND c.role != 'buyer'
			ORDER BY m.id DESC
			LIMIT 2000
		`, accountDBID)
		if mErr != nil {
			return
		}
		defer mRows.Close()
		for mRows.Next() {
			var cid, payloadJSON, content string
			if mRows.Scan(&cid, &payloadJSON, &content) == nil {
				extractIDsFromText(payloadJSON, cid)
				extractIDsFromText(content, cid)
			}
		}
		if rErr := mRows.Err(); rErr != nil {
			slog.Warn("iterate messages during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	// Source B: LWP IMPaas via connMgr.WithClient (when fullHistory or local orders < sold platform_items)
	if connMgr != nil && ctx.Err() == nil && (fullHistory || localOrdersCount < soldItemsCount) {
		if wErr := connMgr.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
			cursor := MaxSafeJSTimestamp
			seenCID := make(map[string]bool)
			var missingOrderCIDs []string
			for page := 0; page < 6; page++ {
				if cctx.Err() != nil {
					break
				}
				convs, nextCursor, hasMore, lErr := cli.ListConversationsPagination(cctx, cursor, 50)
				if lErr != nil || len(convs) == 0 {
					break
				}
				for _, raw := range convs {
					norm := NormalizeIMPaasConversation(raw, sellerUID)
					if norm == nil || norm.ConversationID == "" || seenCID[norm.ConversationID] {
						continue
					}
					seenCID[norm.ConversationID] = true
					isSellerConv := norm.Role != "buyer" || (norm.ItemID != "" && myItemIDs[norm.ItemID])
					if !isSellerConv {
						continue
					}
					if norm.OrderNo != "" {
						addCandidate(norm.OrderNo, norm.ConversationID)
					} else if len(missingOrderCIDs) < 40 {
						missingOrderCIDs = append(missingOrderCIDs, norm.ConversationID)
					}
				}
				if !hasMore || nextCursor <= 0 || nextCursor == cursor {
					break
				}
				cursor = nextCursor
			}

			nowStr := db.FormatUTCTime(db.NowUTC())
			for idx, cid := range missingOrderCIDs {
				if cctx.Err() != nil {
					break
				}
				if idx > 0 {
					select {
					case <-cctx.Done():
						return cctx.Err()
					case <-time.After(120 * time.Millisecond):
					}
				}
				models, _, _, mErr := cli.ListUserMessages(cctx, cid, MaxSafeJSTimestamp, 30)
				if mErr != nil {
					continue
				}
				var foundOrderNo string
				for _, rawUM := range models {
					if nm := NormalizeIMPaasMessage(rawUM, sellerUID); nm != nil && nm.OrderNo != "" {
						addCandidate(nm.OrderNo, cid)
						if foundOrderNo == "" {
							foundOrderNo = nm.OrderNo
						}
					}
				}
				if foundOrderNo != "" {
					if _, uErr := store.DB.ExecContext(cctx, `
						UPDATE chat_conversations
						SET order_no = ?, updated_at = ?
						WHERE account_id = ? AND conversation_id = ? AND TRIM(COALESCE(order_no, '')) = ''
					`, foundOrderNo, nowStr, accountDBID, cid); uErr != nil {
						slog.Warn("backfill conversation order_no during impaas sync failed", "account_id", accountDBID, "conversation_id", cid, "err", uErr)
					}
				}
			}
			return nil
		}); wErr != nil {
			slog.Debug("impaas order discovery skipped", "account_id", accountDBID, "err", wErr)
		}
	}

	// Source C: Legacy MTOP pc.session.sync v3.0 + pc.message.sync v1.0
	if !riskStopped && ctx.Err() == nil {
		sessMaxPages := 1
		msgMaxPages := 1
		if fullHistory {
			sessMaxPages = 12
			msgMaxPages = 2
		}
		var sortIndex int64
		var lastSessID string
		seenSess := make(map[string]bool)
		for sp := 0; sp < sessMaxPages; sp++ {
			if ctx.Err() != nil {
				break
			}
			sRes := FetchSessionsPage(ctx, currentCookie, myIDs, 30, sortIndex, lastSessID, mtopOpts)
			if !sRes.Success {
				if sRes.RiskBlocked || sRes.SessionExpired {
					riskStopped = true
				}
				break
			}
			for _, sess := range sRes.Items {
				if sess.ConversationID == "" || seenSess[sess.ConversationID] {
					continue
				}
				seenSess[sess.ConversationID] = true
				isSellerSess := sess.Role == "seller" || (sess.ItemID != "" && myItemIDs[sess.ItemID])
				if !isSellerSess {
					continue
				}
				if sess.OrderNo != "" {
					addCandidate(sess.OrderNo, sess.ConversationID)
				}
				var msgVer int64
				for mp := 0; mp < msgMaxPages; mp++ {
					if ctx.Err() != nil {
						break
					}
					mRes := FetchMessagesPage(ctx, currentCookie, sess.ConversationID, myIDs, sess.Role, sess.PeerID, 50, msgVer, mtopOpts)
					if !mRes.Success {
						if mRes.RiskBlocked || mRes.SessionExpired {
							riskStopped = true
						}
						break
					}
					for _, msg := range mRes.Items {
						if msg.OrderNo != "" {
							addCandidate(msg.OrderNo, sess.ConversationID)
						}
						if len(msg.Payload) > 0 {
							if pb, jErr := json.Marshal(msg.Payload); jErr == nil {
								extractIDsFromText(string(pb), sess.ConversationID)
							}
						}
						extractIDsFromText(msg.Content, sess.ConversationID)
					}
					if !mRes.HasMore || mRes.NextVersion <= 0 || mRes.NextVersion == msgVer {
						break
					}
					msgVer = mRes.NextVersion
				}
				if riskStopped {
					break
				}
			}
			if riskStopped || !sRes.HasMore || sRes.NextSortIndex <= 0 || (sRes.NextSortIndex == sortIndex && sRes.NextSessionID == lastSessID) {
				break
			}
			sortIndex = sRes.NextSortIndex
			lastSessID = sRes.NextSessionID
		}
	}

	// 3. Filter candidate IDs and batch-hydrate via HydrateOrdersByIDs
	terminalInDB := make(map[string]bool)
	recentCompletedInDB := make(map[string]bool)
	if !fullHistory {
		cutoff15d := db.FormatUTCTime(db.NowUTC().Add(-15 * 24 * time.Hour))
		func() {
			tRows, tErr := rdb.QueryContext(ctx, `
				SELECT order_no, LOWER(status), COALESCE(paid_at, created_at, '')
				FROM orders
				WHERE account_id = ? AND LOWER(status) IN ('completed', 'closed', 'refunded')
			`, accountDBID)
			if tErr != nil {
				return
			}
			defer tRows.Close()
			for tRows.Next() {
				var ono, st, ts string
				if tRows.Scan(&ono, &st, &ts) == nil && ono != "" {
					if st == "closed" || st == "refunded" {
						terminalInDB[ono] = true
					} else if st == "completed" {
						if ts != "" && ts < cutoff15d {
							terminalInDB[ono] = true
						} else {
							recentCompletedInDB[ono] = true
						}
					}
				}
			}
			if rErr := tRows.Err(); rErr != nil {
				slog.Warn("iterate terminal orders during order sync failed", "account_id", accountDBID, "err", rErr)
			}
		}()
	}

	var candidates []string
	nowCheck := time.Now()
	recentCompletedCount := 0
	const maxRecentCompletedRechecks = 10
	const recentCompletedCooldown = 30 * time.Minute
	for ono := range convMap {
		if _, already := byOrderNo[ono]; already {
			continue
		}
		if !fullHistory && terminalInDB[ono] {
			continue
		}
		if !fullHistory && recentCompletedInDB[ono] {
			if recentCompletedCount >= maxRecentCompletedRechecks {
				continue
			}
			if prev, ok := recentCompletedRecheck.Load(ono); ok {
				if prevTime, ok2 := prev.(time.Time); ok2 && nowCheck.Sub(prevTime) < recentCompletedCooldown {
					continue
				}
			}
			recentCompletedRecheck.Store(ono, nowCheck)
			recentCompletedCount++
		}
		candidates = append(candidates, ono)
	}

	if len(candidates) > 0 && !riskStopped && ctx.Err() == nil {
		hydRes := HydrateOrdersByIDs(ctx, currentCookie, candidates, convMap, true, mtopOpts)
		if hydRes != nil {
			if hydRes.RiskControl && guard != nil {
				guard.OpenCircuit(accountDBID)
			}
			mergeIntoByOrderNo(hydRes.Orders)
		}
	}

	// 4. Upsert each OrderNode with strict history redline
	existingNos := make(map[string]bool)
	func() {
		eRows, eErr := rdb.QueryContext(ctx, `SELECT order_no FROM orders WHERE account_id = ?`, accountDBID)
		if eErr != nil {
			return
		}
		defer eRows.Close()
		for eRows.Next() {
			var ono string
			if eRows.Scan(&ono) == nil && ono != "" {
				existingNos[ono] = true
			}
		}
		if rErr := eRows.Err(); rErr != nil {
			slog.Warn("iterate existing order_nos during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	source := "live"
	if fullHistory {
		source = "history"
	}

	for _, node := range byOrderNo {
		if !node.IsSeller || node.OrderNo == "" {
			continue
		}
		if node.ConversationID == "" {
			if cid := convMap[node.OrderNo]; cid != "" {
				node.ConversationID = cid
			}
		}
		paidAt := ParseOrderTime(node.PaidTime)
		orderIsHistory := fullHistory || !node.CanShip || (paidAt != nil && time.Since(*paidAt) > 24*time.Hour)
		wasExisting := existingNos[node.OrderNo]

		ord, _, uErr := UpsertSyncedOrder(ctx, store, accountDBID, node, source, orderIsHistory)
		if uErr != nil || ord == nil {
			continue
		}
		fetched++
		if !wasExisting {
			inserted++
			existingNos[node.OrderNo] = true
		}
		if !orderIsHistory && IsPaidPendingShipOrderStatus(ord.Status) && ShouldTriggerAutoFulfill(ord) {
			autoFulfillCandidates = append(autoFulfillCandidates, ord)
		}
	}

	// 5. Chat-independent periodic recheck for recent completed/pending_rate/shipped/refunding orders
	// that were not covered by merchant.sold.get or active chat conversations (e.g. after-sale refund).
	if !riskStopped && ctx.Err() == nil && recentCompletedCount < maxRecentCompletedRechecks {
		cutoff15d := db.FormatUTCTime(db.NowUTC().Add(-15 * 24 * time.Hour))
		type recheckRow struct {
			orderNo   string
			source    string
			isHistory bool
		}
		var dbRechecks []recheckRow
		func() {
			rRows, rErr := rdb.QueryContext(ctx, `
				SELECT order_no, COALESCE(source, 'poll'), COALESCE(is_history, 0)
				FROM orders
				WHERE account_id = ?
				  AND LOWER(COALESCE(channel, 'xianyu')) IN ('', 'xianyu')
				  AND LOWER(status) IN ('completed', 'pending_rate', 'shipped', 'refunding')
				  AND (COALESCE(paid_at, created_at, '') = '' OR COALESCE(paid_at, created_at, '') >= ?)
				ORDER BY COALESCE(paid_at, created_at, '') DESC
				LIMIT 50
			`, accountDBID, cutoff15d)
			if rErr != nil {
				return
			}
			defer rRows.Close()
			for rRows.Next() {
				var row recheckRow
				var isHistInt int
				if rRows.Scan(&row.orderNo, &row.source, &isHistInt) == nil {
					row.orderNo = strings.TrimSpace(row.orderNo)
					row.isHistory = isHistInt != 0
					if row.orderNo != "" {
						dbRechecks = append(dbRechecks, row)
					}
				}
			}
		}()

		for _, row := range dbRechecks {
			if ctx.Err() != nil || riskStopped || recentCompletedCount >= maxRecentCompletedRechecks {
				break
			}
			if _, already := byOrderNo[row.orderNo]; already {
				continue
			}
			if prev, ok := recentCompletedRecheck.Load(row.orderNo); ok {
				if prevTime, ok2 := prev.(time.Time); ok2 && nowCheck.Sub(prevTime) < recentCompletedCooldown {
					continue
				}
			}
			recentCompletedRecheck.Store(row.orderNo, nowCheck)
			recentCompletedCount++

			det := FetchOrderDetail(ctx, currentCookie, row.orderNo, mtopOpts)
			if !det.Success {
				if det.Raw != nil && (det.Raw.RGV587 || det.Raw.RiskBlocked || det.Raw.SessionExpired) {
					riskStopped = true
					if guard != nil && (det.Raw.RGV587 || det.Raw.RiskBlocked) {
						guard.OpenCircuit(accountDBID)
					}
					break
				}
				continue
			}
			if !det.IsSeller {
				continue
			}
			node := det.OrderNode
			if node.ConversationID == "" {
				if cid := convMap[node.OrderNo]; cid != "" {
					node.ConversationID = cid
				}
			}
			if _, _, uErr := UpsertSyncedOrder(ctx, store, accountDBID, node, row.source, row.isHistory); uErr == nil {
				fetched++
			}
		}
	}

	return fetched, inserted, autoFulfillCandidates, nil
}
