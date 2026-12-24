package xianyu

import (
	"context"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"log"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// FetchSessionsPage calls mtop.taobao.idlemessage.pc.session.sync v3.0.
func FetchSessionsPage(ctx context.Context, cookie string, myIDs map[string]bool, fetchNum int, sortIndex int64, sessionID string, opts *MTOPOptions) *SessionsPageResult {
	if fetchNum <= 0 {
		fetchNum = 30
	}
	if fetchNum > 50 {
		fetchNum = 50
	}
	reqData := map[string]any{
		"sessionTypes": "[1,19,15,32,65,3,44,51,52,24]",
		"fetchNum":     fetchNum,
	}
	if sortIndex > 0 {
		reqData["sortIndex"] = sortIndex
		if sessionID != "" {
			if sidInt, err := strconv.ParseInt(sessionID, 10, 64); err == nil {
				reqData["sessionId"] = sidInt
			} else {
				reqData["sessionId"] = sessionID
			}
		}
	}
	o := cloneMTOPOptions(opts, nil)
	o.Version = "3.0"
	res := MTOPCall(ctx, cookie, IMSessionSyncAPI, reqData, o)
	out := &SessionsPageResult{
		Success:        res.Success,
		Error:          res.Error,
		SessionExpired: res.SessionExpired,
		RiskBlocked:    res.RiskBlocked || res.RGV587 || res.RiskControl,
		Cookie:         firstNonEmpty(res.Cookie, cookie),
	}
	if !res.Success {
		return out
	}
	payload := res.InnerData()
	for _, e := range asSlice(payload["sessions"]) {
		if em := asMap(e); em != nil {
			if norm := NormalizeSession(em, myIDs); norm != nil {
				out.Items = append(out.Items, *norm)
			}
		}
	}
	out.HasMore = asBool(payload["hasMore"]) && len(out.Items) > 0
	if len(out.Items) > 0 {
		last := out.Items[len(out.Items)-1]
		out.NextSortIndex = last.SortIndex
		out.NextSessionID = last.ConversationID
	}
	return out
}

// FetchMessagesPage calls mtop.taobao.idlemessage.pc.message.sync v1.0.
func FetchMessagesPage(ctx context.Context, cookie, sessionID string, myIDs map[string]bool, role, peerID string, fetchs int, version int64, opts *MTOPOptions) *MessagesPageResult {
	if fetchs <= 0 {
		fetchs = 30
	}
	if fetchs > 100 {
		fetchs = 100
	}
	var sidVal any = sessionID
	if sidInt, err := strconv.ParseInt(sessionID, 10, 64); err == nil {
		sidVal = sidInt
	}
	reqObj := map[string]any{
		"type":              1,
		"fetchs":            fetchs,
		"sessionId":         sidVal,
		"start":             0,
		"includeRequestMsg": true,
	}
	if version > 0 {
		reqObj["version"] = version
	}
	reqBytes, _ := marshalCompactJSON(reqObj)
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	res := MTOPCall(ctx, cookie, IMMessageSyncAPI, map[string]any{"req": string(reqBytes)}, o)
	out := &MessagesPageResult{
		Success:        res.Success,
		Error:          res.Error,
		SessionExpired: res.SessionExpired,
		RiskBlocked:    res.RiskBlocked || res.RGV587 || res.RiskControl,
		Cookie:         firstNonEmpty(res.Cookie, cookie),
	}
	if !res.Success {
		return out
	}
	payload := res.InnerData()
	var minVer int64
	for _, r := range asSlice(payload["messages"]) {
		if rm := asMap(r); rm != nil {
			if norm := NormalizeMessage(rm, myIDs, role, peerID); norm != nil {
				out.Items = append(out.Items, *norm)
				if norm.Version > 0 && (minVer == 0 || norm.Version < minVer) {
					minVer = norm.Version
				}
			}
		}
	}
	out.NextVersion = minVer
	out.HasMore = asBool(payload["hasMore"]) && minVer > 0
	return out
}

// FetchLoginUser calls mtop.taobao.idlemessage.pc.loginuser.get v1.0.
func FetchLoginUser(ctx context.Context, cookie string, opts *MTOPOptions) (userID, mainUserID string, err error) {
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	res := MTOPCall(ctx, cookie, IMLoginUserAPI, map[string]any{}, o)
	if !res.Success {
		return "", "", &MTOPError{Message: firstNonEmpty(res.Error, "获取当前登录用户失败"), Result: res}
	}
	d := res.InnerData()
	return mapStr(d, "userId"), mapStr(d, "mainUserId"), nil
}

// FetchIMUserInfo queries peer nickname and avatar via mtop.taobao.idlemessage.pc.user.query v4.0
// with fallback to mtop.taobao.idlemessage.user.query v1.0.
func FetchIMUserInfo(ctx context.Context, cookie, sessionID, peerUID string, isOwner bool, opts *MTOPOptions) (nick, avatar string) {
	peerUID = stripGoofishDomain(peerUID)
	sessID := strings.TrimSpace(sessionID)
	if strings.TrimSpace(cookie) == "" || (peerUID == "" && sessID == "") {
		return "", ""
	}
	o := cloneMTOPOptions(opts, nil)
	o.Version = "4.0"
	extraParams := make(map[string]string, len(o.ExtraParams)+1)
	for k, v := range o.ExtraParams {
		extraParams[k] = v
	}
	extraParams["spm_cnt"] = "a21ybx.im.0.0"
	o.ExtraParams = extraParams

	req := map[string]any{
		"type":        0,
		"sessionType": 1,
		"sessionId":   sessID,
		"isOwner":     isOwner,
	}
	res := MTOPCall(ctx, cookie, IMUserQueryPCAPI, req, o)
	if !res.Success && !res.SessionExpired && !res.RGV587 && peerUID != "" {
		o2 := cloneMTOPOptions(opts, nil)
		o2.Version = "1.0"
		res2 := MTOPCall(ctx, cookie, IMUserQueryBaseAPI, map[string]any{
			"type":      1,
			"userId":    peerUID,
			"sessionId": sessID,
		}, o2)
		if res2.Success {
			res = res2
		}
	}
	if !res.Success {
		return "", ""
	}
	d := res.InnerData()
	if ui := asMap(d["userInfo"]); ui != nil {
		d = ui
	}
	nick = firstNonEmpty(mapStr(d, "fishNick"), mapStr(d, "userNick"), mapStr(d, "nick"))
	avatar = firstNonEmpty(mapStr(d, "logo"), mapStr(d, "avatar"), mapStr(d, "headPic"))
	return nick, avatar
}

// SyncAccountChats synchronizes conversations and messages for an account via IMPaas LWP RPCs
// (falling back to MTOP pc.session.sync/pc.message.sync only if LWP fails), and updates chat_sync_states.
func SyncAccountChats(ctx context.Context, store *db.Store, connMgr *ConnectionManager, guard *RiskGuard, accountDBID int64, mode string) (convsTotal int, msgsImported int, err error) {
	if store == nil || store.DB == nil {
		return 0, 0, fmt.Errorf("database store is nil")
	}
	if mode != "incremental" && mode != "history" {
		mode = "incremental"
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_sync_states
		(account_id, status, mode, phase, conversations_total, conversations_done, messages_imported, messages_skipped, error, started_at, updated_at, created_at)
		VALUES (?, 'running', ?, 'sessions', 0, 0, 0, 0, '', ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			status = 'running', mode = excluded.mode, phase = 'sessions', error = '',
			started_at = excluded.started_at, updated_at = excluded.updated_at
	`, accountDBID, mode, nowStr, nowStr, nowStr)

	markFailed := func(syncErr error) (int, int, error) {
		finStr := db.FormatUTCTime(db.NowUTC())
		errMsg := truncateRunes(syncErr.Error(), 1000)
		_, _ = store.DB.ExecContext(context.Background(), `
			UPDATE chat_sync_states
			SET status = 'error', phase = 'error', error = ?, finished_at = ?, updated_at = ?
			WHERE account_id = ?
		`, errMsg, finStr, finStr, accountDBID)
		return convsTotal, msgsImported, syncErr
	}

	var acctID, acctNickname, cookie string
	if qErr := store.DB.QueryRowContext(ctx, `SELECT account_id, nickname, cookie FROM accounts WHERE id = ?`, accountDBID).Scan(&acctID, &acctNickname, &cookie); qErr != nil {
		return markFailed(fmt.Errorf("加载账号失败: %w", qErr))
	}
	if opened, decErr := store.OpenCookie(cookie); decErr != nil {
		return markFailed(fmt.Errorf("解密账号 Cookie 失败: %w", decErr))
	} else {
		cookie = opened
	}
	if strings.TrimSpace(cookie) == "" {
		return markFailed(fmt.Errorf("账号未配置 Cookie"))
	}
	if guard != nil {
		if open, rem := guard.IsCircuitOpen(accountDBID); open {
			return markFailed(&RiskControlError{Message: "账号风控冷却中", Remaining: rem})
		}
	}

	myUID := firstNonEmpty(ExtractAccountID(cookie), acctID)
	myIDs := map[string]bool{myUID: true}
	if acctID != "" {
		myIDs[acctID] = true
	}

	RepairPollutedChatData(ctx, store, accountDBID, myUID, acctNickname)

	var mtopOpts *MTOPOptions
	if connMgr != nil && connMgr.MTOPOpts != nil {
		mtopOpts = cloneMTOPOptions(connMgr.MTOPOpts, MakeCookieUpdater(store, accountDBID))
	} else {
		mtopOpts = &MTOPOptions{OnCookieUpdate: MakeCookieUpdater(store, accountDBID)}
	}
	mtopOpts.RiskGuard = guard
	mtopOpts.AccountDBID = accountDBID
	mtopOpts.IsWrite = false

	// Snapshot existing conversation versions/timestamps/message_counts/nicks/avatars before upserting.
	type prevConvInfo struct {
		version      int64
		sortIndex    int64
		messageCount int
		buyerNick    string
		buyerAvatar  string
	}
	prevMap := make(map[string]prevConvInfo)
	func() {
		pRows, pErr := store.Reader().QueryContext(ctx, `SELECT conversation_id, platform_version, sort_index, message_count, buyer_nick, buyer_avatar FROM chat_conversations WHERE account_id = ?`, accountDBID)
		if pErr != nil {
			return
		}
		defer pRows.Close()
		for pRows.Next() {
			var cid, bnick, bavatar string
			var ver, sortIdx int64
			var mCnt int
			if pRows.Scan(&cid, &ver, &sortIdx, &mCnt, &bnick, &bavatar) == nil {
				prevMap[cid] = prevConvInfo{version: ver, sortIndex: sortIdx, messageCount: mCnt, buyerNick: bnick, buyerAvatar: bavatar}
			}
		}
		_ = pRows.Err()
	}()

	maxConvPages := 1
	convPageSize := 30
	if mode == "history" || (mode == "incremental" && len(prevMap) < 20) {
		maxConvPages = 10
		convPageSize = 50
	}

	var sessions []NormalizedSession
	seenCID := make(map[string]bool)
	usedLWP := false

	// Primary path: LWP IMPaas RPCs
	var lwpErr error
	if connMgr != nil {
		lwpErr = connMgr.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
			cursor := MaxSafeJSTimestamp
			for page := 0; page < maxConvPages; page++ {
				convs, nextCursor, hasMore, err := cli.ListConversationsPagination(cctx, cursor, convPageSize)
				if err != nil {
					return err
				}
				for _, raw := range convs {
					if norm := NormalizeIMPaasConversation(raw, myUID); norm != nil && !seenCID[norm.ConversationID] {
						seenCID[norm.ConversationID] = true
						sessions = append(sessions, *norm)
					}
				}
				if !hasMore || nextCursor <= 0 || nextCursor == cursor {
					break
				}
				cursor = nextCursor
			}
			usedLWP = true

			// Enrich up to 25 sessions missing PeerNick or PeerAvatar via MTOP FetchIMUserInfo.
			enriched := 0
			for i := range sessions {
				if enriched >= 25 {
					break
				}
				if acctNickname != "" && strings.EqualFold(strings.TrimSpace(sessions[i].PeerNick), strings.TrimSpace(acctNickname)) {
					sessions[i].PeerNick = ""
				}
				prev := prevMap[sessions[i].ConversationID]
				needNick := strings.TrimSpace(sessions[i].PeerNick) == "" && strings.TrimSpace(prev.buyerNick) == ""
				needAvatar := strings.TrimSpace(sessions[i].PeerAvatar) == "" && strings.TrimSpace(prev.buyerAvatar) == ""
				if !needNick && !needAvatar {
					continue
				}
				if sessions[i].PeerID == "" {
					continue
				}
				if enriched > 0 && imUserInfoPaceDelay > 0 {
					select {
					case <-cctx.Done():
						break
					case <-time.After(imUserInfoPaceDelay):
					}
				}
				enriched++
				infoCtx, infoCancel := context.WithTimeout(cctx, 4*time.Second)
				nick, avatar := FetchIMUserInfo(infoCtx, cookie, sessions[i].ConversationID, sessions[i].PeerID, false, mtopOpts)
				infoCancel()
				if nick != "" && isValidPeerNick(nick) && (acctNickname == "" || !strings.EqualFold(strings.TrimSpace(nick), strings.TrimSpace(acctNickname))) {
					sessions[i].PeerNick = nick
				}
				if avatar != "" {
					sessions[i].PeerAvatar = avatar
				}
			}

			convsTotal = len(sessions)
			_, _ = store.DB.ExecContext(cctx, `
				UPDATE chat_sync_states SET phase = 'messages', conversations_total = ?, updated_at = ? WHERE account_id = ?
			`, convsTotal, db.FormatUTCTime(db.NowUTC()), accountDBID)

			// Determine which sessions need message sync.
			msgFetchedConvs := 0
			upsertFailed := 0
			var lastUpsertErr error
			msgAttempted := 0
			msgUpsertFailed := 0
			var lastMsgUpsertErr error
			for idx, sess := range sessions {
				if uErr := UpsertChatConversation(cctx, store, accountDBID, sess); uErr != nil {
					log.Printf("[chat_sync] UpsertChatConversation account=%d conv=%s error: %v", accountDBID, sess.ConversationID, uErr)
					upsertFailed++
					lastUpsertErr = uErr
					continue
				}

				needMsgs := mode == "history"
				if mode == "incremental" {
					prev, existed := prevMap[sess.ConversationID]
					changed := !existed || prev.messageCount == 0 ||
						(sess.Version > 0 && sess.Version > prev.version) ||
						(sess.SortIndex > 0 && sess.SortIndex > prev.sortIndex)
					if changed && msgFetchedConvs < 15 {
						needMsgs = true
					}
				}

				if needMsgs {
					msgFetchedConvs++
					maxMsgPages := 1
					msgPageSize := 30
					if mode == "history" {
						maxMsgPages = 3
						msgPageSize = 50
					}
					mCursor := MaxSafeJSTimestamp
					discoveredOrderNo := sess.OrderNo
					discoveredPeerNick := sess.PeerNick
					for mp := 0; mp < maxMsgPages; mp++ {
						models, nextMC, mHasMore, mErr := cli.ListUserMessages(cctx, sess.ConversationID, mCursor, msgPageSize)
						if mErr != nil {
							break
						}
						for _, rm := range models {
							nm := NormalizeIMPaasMessage(rm, myUID)
							if nm == nil {
								continue
							}
							if nm.SessionID == "" {
								nm.SessionID = sess.ConversationID
							}
							if nm.OrderNo != "" && discoveredOrderNo == "" {
								discoveredOrderNo = nm.OrderNo
							}
							if discoveredPeerNick == "" && nm.SenderID == sess.PeerID && isValidPeerNick(nm.SenderNick) && (acctNickname == "" || !strings.EqualFold(strings.TrimSpace(nm.SenderNick), strings.TrimSpace(acctNickname))) {
								discoveredPeerNick = nm.SenderNick
							}
							msgAttempted++
							if ins, mErr := UpsertChatMessage(cctx, store, accountDBID, *nm, mode); mErr != nil {
								msgUpsertFailed++
								lastMsgUpsertErr = mErr
								slog.Warn("UpsertChatMessage (lwp) failed", "account_id", accountDBID, "conv_id", sess.ConversationID, "err", mErr)
							} else if ins {
								msgsImported++
								if mode != "history" && nm.Direction == "out" && nm.CreatedAt != nil && time.Since(nm.CreatedAt.UTC()) <= 10*time.Minute {
									MaybePauseConversationOnManualOut(cctx, store, accountDBID, *nm, "sync", nm.CreatedAt.UTC())
								}
								if IsBuyerRatedTip(nm.Content) && discoveredOrderNo != "" {
									_, _ = store.DB.ExecContext(cctx, `UPDATE orders SET buyer_rated_at = COALESCE(buyer_rated_at, ?), updated_at = ? WHERE account_id = ? AND order_no = ?`, db.FormatUTCTime(db.NowUTC()), db.FormatUTCTime(db.NowUTC()), accountDBID, discoveredOrderNo)
								}
							}
						}
						if !mHasMore || nextMC <= 0 || nextMC == mCursor {
							break
						}
						mCursor = nextMC
					}
					if _, uErr := store.DB.ExecContext(cctx, `
						UPDATE chat_conversations
						SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
						    order_no = CASE WHEN ? != '' THEN ? ELSE order_no END,
						    buyer_nick = CASE WHEN TRIM(COALESCE(buyer_nick, '')) = '' AND ? != '' THEN ? ELSE buyer_nick END,
						    updated_at = ?
						WHERE account_id = ? AND conversation_id = ?
					`, accountDBID, sess.ConversationID, discoveredOrderNo, discoveredOrderNo, discoveredPeerNick, discoveredPeerNick, db.FormatUTCTime(db.NowUTC()), accountDBID, sess.ConversationID); uErr != nil {
						slog.Warn("update chat_conversations metadata (lwp) failed", "account_id", accountDBID, "conv_id", sess.ConversationID, "err", uErr)
					}
					if discoveredOrderNo != "" {
						BackfillOrderConversationID(cctx, store, accountDBID, sess.ConversationID, discoveredOrderNo, sess.PeerID)
					}
				}
				if strings.TrimSpace(sess.LastMessage) == "" {
					BackfillConversationLastMessage(cctx, store, accountDBID, sess.ConversationID)
				}

				if _, sErr := store.DB.ExecContext(cctx, `
					UPDATE chat_sync_states SET conversations_done = ?, messages_imported = ?, updated_at = ? WHERE account_id = ?
				`, idx+1, msgsImported, db.FormatUTCTime(db.NowUTC()), accountDBID); sErr != nil {
					slog.Warn("update chat_sync_states progress (lwp) failed", "account_id", accountDBID, "err", sErr)
				}
			}
			if len(sessions) > 0 && upsertFailed == len(sessions) {
				return fmt.Errorf("所有会话写入失败 (%d/%d): %w", upsertFailed, len(sessions), lastUpsertErr)
			}
			if msgAttempted > 0 && msgUpsertFailed == msgAttempted {
				return fmt.Errorf("所有消息写入失败 (%d/%d): %w", msgUpsertFailed, msgAttempted, lastMsgUpsertErr)
			}
			return nil
		})
	} else {
		lwpErr = fmt.Errorf("IM 连接管理器未初始化")
	}

	if usedLWP && lwpErr != nil {
		return markFailed(lwpErr)
	}

	// Fallback path: MTOP pc.session.sync / pc.message.sync ONLY if LWP failed.
	if !usedLWP {
		var sortIndex int64
		var nextSID string
		mtopOK := false
		var mtopErrMsg string
		for page := 0; page < maxConvPages; page++ {
			res := FetchSessionsPage(ctx, cookie, myIDs, convPageSize, sortIndex, nextSID, mtopOpts)
			if !res.Success {
				mtopErrMsg = firstNonEmpty(res.Error, "MTOP 会话同步失败")
				if guard != nil {
					guard.InspectPlatformResultForRisk(ctx, store, accountDBID, map[string]any{
						"success":         false,
						"error":           mtopErrMsg,
						"session_expired": res.SessionExpired,
						"risk_control":    res.RiskBlocked,
					})
				}
				break
			}
			mtopOK = true
			if res.Cookie != "" {
				cookie = res.Cookie
			}
			for _, item := range res.Items {
				if !seenCID[item.ConversationID] {
					seenCID[item.ConversationID] = true
					sessions = append(sessions, item)
				}
			}
			if !res.HasMore || res.NextSortIndex <= 0 || res.NextSortIndex == sortIndex {
				break
			}
			sortIndex = res.NextSortIndex
			nextSID = res.NextSessionID
		}
		if !mtopOK {
			return markFailed(fmt.Errorf("LWP 会话同步失败(%v) 且 MTOP 降级失败(%s)", lwpErr, mtopErrMsg))
		}

		convsTotal = len(sessions)
		upsertFailed := 0
		var lastUpsertErr error
		msgAttempted := 0
		msgUpsertFailed := 0
		var lastMsgUpsertErr error
		for idx, sess := range sessions {
			if uErr := UpsertChatConversation(ctx, store, accountDBID, sess); uErr != nil {
				log.Printf("[chat_sync] UpsertChatConversation (mtop) account=%d conv=%s error: %v", accountDBID, sess.ConversationID, uErr)
				upsertFailed++
				lastUpsertErr = uErr
				continue
			}
			mPage := FetchMessagesPage(ctx, cookie, sess.ConversationID, myIDs, sess.Role, sess.PeerID, 30, 0, mtopOpts)
			discoveredOrderNo := sess.OrderNo
			for _, m := range mPage.Items {
				if m.OrderNo != "" && discoveredOrderNo == "" {
					discoveredOrderNo = m.OrderNo
				}
				msgAttempted++
				if ins, mErr := UpsertChatMessage(ctx, store, accountDBID, m, mode); mErr != nil {
					msgUpsertFailed++
					lastMsgUpsertErr = mErr
					slog.Warn("UpsertChatMessage (mtop) failed", "account_id", accountDBID, "conv_id", sess.ConversationID, "err", mErr)
				} else if ins {
					msgsImported++
					if mode != "history" && m.Direction == "out" && m.CreatedAt != nil && time.Since(m.CreatedAt.UTC()) <= 10*time.Minute {
						MaybePauseConversationOnManualOut(ctx, store, accountDBID, m, "sync", m.CreatedAt.UTC())
					}
					if IsBuyerRatedTip(m.Content) && discoveredOrderNo != "" {
						_, _ = store.DB.ExecContext(ctx, `UPDATE orders SET buyer_rated_at = COALESCE(buyer_rated_at, ?), updated_at = ? WHERE account_id = ? AND order_no = ?`, db.FormatUTCTime(db.NowUTC()), db.FormatUTCTime(db.NowUTC()), accountDBID, discoveredOrderNo)
					}
				}
			}
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE chat_conversations
				SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
				    order_no = CASE WHEN ? != '' THEN ? ELSE order_no END,
				    updated_at = ?
				WHERE account_id = ? AND conversation_id = ?
			`, accountDBID, sess.ConversationID, discoveredOrderNo, discoveredOrderNo, db.FormatUTCTime(db.NowUTC()), accountDBID, sess.ConversationID); uErr != nil {
				slog.Warn("update chat_conversations metadata (mtop) failed", "account_id", accountDBID, "conv_id", sess.ConversationID, "err", uErr)
			}
			if discoveredOrderNo != "" {
				BackfillOrderConversationID(ctx, store, accountDBID, sess.ConversationID, discoveredOrderNo, sess.PeerID)
			}
			if strings.TrimSpace(sess.LastMessage) == "" {
				BackfillConversationLastMessage(ctx, store, accountDBID, sess.ConversationID)
			}
			if _, sErr := store.DB.ExecContext(ctx, `
				UPDATE chat_sync_states SET conversations_done = ?, messages_imported = ?, updated_at = ? WHERE account_id = ?
			`, idx+1, msgsImported, db.FormatUTCTime(db.NowUTC()), accountDBID); sErr != nil {
				slog.Warn("update chat_sync_states progress (mtop) failed", "account_id", accountDBID, "err", sErr)
			}
		}
		if len(sessions) > 0 && upsertFailed == len(sessions) {
			return markFailed(fmt.Errorf("所有会话写入失败 (%d/%d): %w", upsertFailed, len(sessions), lastUpsertErr))
		}
		if msgAttempted > 0 && msgUpsertFailed == msgAttempted {
			return markFailed(fmt.Errorf("所有消息写入失败 (%d/%d): %w", msgUpsertFailed, msgAttempted, lastMsgUpsertErr))
		}
	}

	finStr := db.FormatUTCTime(db.NowUTC())
	if mode == "incremental" {
		_, _ = store.DB.ExecContext(context.Background(), `
			UPDATE chat_sync_states
			SET status = 'done', phase = 'done', conversations_total = ?, conversations_done = ?,
			    messages_imported = ?, error = '', finished_at = ?, last_success_at = ?, last_incremental_at = ?, updated_at = ?
			WHERE account_id = ?
		`, convsTotal, convsTotal, msgsImported, finStr, finStr, finStr, finStr, accountDBID)
	} else {
		_, _ = store.DB.ExecContext(context.Background(), `
			UPDATE chat_sync_states
			SET status = 'done', phase = 'done', conversations_total = ?, conversations_done = ?,
			    messages_imported = ?, error = '', finished_at = ?, last_success_at = ?, history_imported_at = ?, updated_at = ?
			WHERE account_id = ?
		`, convsTotal, convsTotal, msgsImported, finStr, finStr, finStr, finStr, accountDBID)
	}

	return convsTotal, msgsImported, nil
}
