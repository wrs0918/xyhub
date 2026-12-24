package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func parsePayloadJSON(raw string) map[string]any {
	s := strings.TrimSpace(raw)
	if s == "" || s == "{}" || s == "null" {
		return map[string]any{}
	}
	var m map[string]any
	if err := xianyu.UnmarshalJSONPreserveInts([]byte(s), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	limit := parseQueryInt(r, "limit", 200)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "account_id = ?")
		args = append(args, *accID)
	}
	if convID != "" {
		conds = append(conds, "conversation_id = ?")
		args = append(args, convID)
	}
	args = append(args, limit)

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, conversation_id, sender_id, content, direction, handled, created_at,
		       COALESCE(msg_type, 'text'), COALESCE(payload_json, '{}'), COALESCE(source, '')
		FROM messages
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	type msgDTO struct {
		ID             int64          `json:"id"`
		AccountID      int64          `json:"account_id"`
		ConversationID string         `json:"conversation_id"`
		SenderID       string         `json:"sender_id"`
		Content        string         `json:"content"`
		Direction      string         `json:"direction"`
		MsgType        string         `json:"msg_type"`
		Payload        map[string]any `json:"payload"`
		Auto           bool           `json:"auto"`
		Handled        bool           `json:"handled"`
		CreatedAt      string         `json:"created_at"`
	}
	out := []msgDTO{}
	for rows.Next() {
		var m msgDTO
		var payloadJSON, source string
		if rows.Scan(&m.ID, &m.AccountID, &m.ConversationID, &m.SenderID, &m.Content, &m.Direction, &m.Handled, &m.CreatedAt, &m.MsgType, &payloadJSON, &source) == nil {
			m.Payload = parsePayloadJSON(payloadJSON)
			m.Auto = source == "auto"
			out = append(out, m)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID      int64  `json:"account_id"`
		ConversationID string `json:"conversation_id"`
		ReceiverID     string `json:"receiver_id"`
		Content        string `json:"content"`
		DryRun         bool   `json:"dry_run"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		writeError(w, http.StatusBadRequest, "消息内容不能为空")
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"dry_run": true,
			"message": "消息试运行预览（未实际发送）",
		})
		return
	}
	if s.ConnMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "IM 连接管理器未启动")
		return
	}
	serverMsgID, err := s.ConnMgr.SendTextWithID(r.Context(), body.AccountID, body.ConversationID, body.ReceiverID, body.Content)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	nowUTC := db.NowUTC()
	extID := strings.TrimSpace(serverMsgID)
	if extID == "" {
		extID = "manual-" + xianyu.GenerateUUID()
	}
	_, _ = xianyu.UpsertChatMessage(r.Context(), s.Store, body.AccountID, xianyu.NormalizedMessage{
		ExternalID: extID,
		SessionID:  body.ConversationID,
		SenderID:   "me",
		Direction:  "out",
		Content:    body.Content,
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &nowUTC,
	}, "manual")
	if strings.TrimSpace(body.ConversationID) != "" {
		_ = xianyu.UpsertChatConversation(r.Context(), s.Store, body.AccountID, xianyu.NormalizedSession{
			ConversationID:       body.ConversationID,
			PeerID:               body.ReceiverID,
			LastMessage:          body.Content,
			LastMessageAt:        &nowUTC,
			LastMessageDirection: "out",
			Unread:               0,
		})
		_, _ = xianyu.MarkConversationAIPausedByTakeover(r.Context(), s.Store, body.AccountID, body.ConversationID, nowUTC)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"dry_run": false,
		"message": "消息已发送",
	})
}

func (s *Server) ensureAICSSchema(ctx context.Context) {
	if s != nil && s.Store != nil && s.Store.DB != nil {
		_ = db.EnsureAICSMigrations(ctx, s.Store.DB)
	}
}

func (s *Server) lookupConversation(ctx context.Context, ref string) (map[string]any, int64, int64, string, string, error) {
	s.ensureAICSSchema(ctx)
	_ = db.EnsureP3Migrations(ctx, s.Store.DB)
	raw := strings.TrimSpace(ref)
	query := `
		SELECT id, account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar,
		       item_id, item_title, item_image, last_message, last_message_at, last_message_direction,
		       unread_count, message_count, order_no, history_complete, last_read_at, ai_paused_until,
		       COALESCE(buyer_note, '')
		FROM chat_conversations
	`
	rdb := s.Store.Reader()
	var row *sql.Row
	if idNum, err := strconv.ParseInt(raw, 10, 64); err == nil {
		row = rdb.QueryRowContext(ctx, query+` WHERE id = ?`, idNum)
	} else {
		row = rdb.QueryRowContext(ctx, query+` WHERE conversation_id = ? ORDER BY id ASC LIMIT 1`, raw)
	}
	var (
		id, accID           int64
		convID, role        string
		buyerID, buyerNick  string
		buyerAvatar         string
		itemID, itemTitle   string
		itemImage           string
		lastMsg             string
		lastMsgAt           sql.NullString
		lastMsgDir          string
		unreadCnt, msgCnt   int
		orderNo             string
		historyComplete     bool
		lastReadAt          sql.NullString
		aiPausedUntilRaw    sql.NullString
		buyerNote           string
	)
	if err := row.Scan(
		&id, &accID, &convID, &role, &buyerID, &buyerNick, &buyerAvatar,
		&itemID, &itemTitle, &itemImage, &lastMsg, &lastMsgAt, &lastMsgDir,
		&unreadCnt, &msgCnt, &orderNo, &historyComplete, &lastReadAt, &aiPausedUntilRaw,
		&buyerNote,
	); err != nil {
		return nil, 0, 0, "", "", err
	}
	activePausedUntil := xianyu.ActivePausedUntilString(aiPausedUntilRaw.String, db.NowUTC())
	dto := map[string]any{
		"id":                     id,
		"account_id":             accID,
		"conversation_id":        convID,
		"role":                   role,
		"buyer_id":               buyerID,
		"buyer_nick":             buyerNick,
		"buyer_avatar":           buyerAvatar,
		"item_id":                itemID,
		"item_title":             itemTitle,
		"item_image":             itemImage,
		"last_message":           lastMsg,
		"last_message_at":        nullStrPtr(lastMsgAt.String),
		"last_message_direction": lastMsgDir,
		"unread_count":           unreadCnt,
		"message_count":          msgCnt,
		"order_no":               orderNo,
		"history_complete":       historyComplete,
		"last_read_at":           nullStrPtr(lastReadAt.String),
		"ai_paused":              activePausedUntil != nil,
		"ai_paused_until":        activePausedUntil,
		"buyer_note":             buyerNote,
	}
	return dto, id, accID, convID, buyerID, nil
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.ensureAICSSchema(ctx)
	accID := parseQueryInt64Ptr(r, "account_id")
	convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	unreadOnly := parseQueryBoolPtr(r, "unread_only")
	limit := parseQueryInt(r, "limit", 30)
	offset := parseQueryInt(r, "offset", 0)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "account_id = ?")
		args = append(args, *accID)
	}
	if role != "" {
		conds = append(conds, "role = ?")
		args = append(args, role)
	}
	if convID != "" {
		conds = append(conds, "conversation_id = ?")
		args = append(args, convID)
	}
	if unreadOnly != nil && *unreadOnly {
		conds = append(conds, "unread_count > 0")
	}
	if q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(buyer_nick LIKE ? OR buyer_id LIKE ? OR item_title LIKE ? OR last_message LIKE ? OR order_no LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	where := strings.Join(conds, " AND ")
	rdb := s.Store.Reader()
	var total, unreadTotal int
	_ = rdb.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(unread_count), 0) FROM chat_conversations WHERE "+where, args...).Scan(&total, &unreadTotal)

	_ = db.EnsureP3Migrations(ctx, s.Store.DB)
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := rdb.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar,
		       item_id, item_title, item_image, last_message, last_message_at, last_message_direction,
		       unread_count, message_count, order_no, history_complete, last_read_at, ai_paused_until,
		       COALESCE(buyer_note, '')
		FROM chat_conversations
		WHERE `+where+`
		ORDER BY last_message_at IS NULL, last_message_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	nowUTC := db.NowUTC()
	items := []map[string]any{}
	for rows.Next() {
		var (
			id, aID            int64
			cID, rRole         string
			buyerID, buyerNick string
			buyerAvatar        string
			itemID, itemTitle  string
			itemImage          string
			lastMsg            string
			lastMsgAt          sql.NullString
			lastMsgDir         string
			unreadCnt, msgCnt  int
			orderNo            string
			historyComplete    bool
			lastReadAt         sql.NullString
			aiPausedUntilRaw   sql.NullString
			buyerNote          string
		)
		if rows.Scan(
			&id, &aID, &cID, &rRole, &buyerID, &buyerNick, &buyerAvatar,
			&itemID, &itemTitle, &itemImage, &lastMsg, &lastMsgAt, &lastMsgDir,
			&unreadCnt, &msgCnt, &orderNo, &historyComplete, &lastReadAt, &aiPausedUntilRaw,
			&buyerNote,
		) != nil {
			continue
		}
		activePausedUntil := xianyu.ActivePausedUntilString(aiPausedUntilRaw.String, nowUTC)
		items = append(items, map[string]any{
			"id":                     id,
			"account_id":             aID,
			"conversation_id":        cID,
			"role":                   rRole,
			"buyer_id":               buyerID,
			"buyer_nick":             buyerNick,
			"buyer_avatar":           buyerAvatar,
			"item_id":                itemID,
			"item_title":             itemTitle,
			"item_image":             itemImage,
			"last_message":           lastMsg,
			"last_message_at":        nullStrPtr(lastMsgAt.String),
			"last_message_direction": lastMsgDir,
			"unread_count":           unreadCnt,
			"message_count":          msgCnt,
			"order_no":               orderNo,
			"history_complete":       historyComplete,
			"last_read_at":           nullStrPtr(lastReadAt.String),
			"ai_paused":              activePausedUntil != nil,
			"ai_paused_until":        activePausedUntil,
			"buyer_note":             buyerNote,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":        items,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"unread_total": unreadTotal,
	})
}

func (s *Server) handleChatSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	where := "role = 'seller'"
	args := []any{}
	if accID != nil {
		where += " AND account_id = ?"
		args = append(args, *accID)
	}
	var total, unreadConvs, unreadTotal int
	_ = s.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN unread_count > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(unread_count), 0)
		FROM chat_conversations WHERE `+where, args...).Scan(&total, &unreadConvs, &unreadTotal)

	writeJSON(w, http.StatusOK, map[string]any{
		"conversations":        total,
		"unread_conversations": unreadConvs,
		"unread_total":         unreadTotal,
		"sync":                 s.loadChatSyncStates(ctx, accID),
	})
}

func (s *Server) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	dto, _, _, _, _, err := s.lookupConversation(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) lazySyncConversationMessages(ctx context.Context, accID int64, convID, peerID, orderNo string) {
	convID = strings.TrimSpace(convID)
	if s == nil || s.Store == nil || s.Store.DB == nil || accID <= 0 || convID == "" {
		return
	}
	if s.ConnMgr != nil {
		var acctID, cookie string
		_ = s.Store.Reader().QueryRowContext(ctx, `SELECT account_id, cookie FROM accounts WHERE id = ?`, accID).Scan(&acctID, &cookie)
		if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
			cookie = opened
		}
		myUID := strings.TrimSpace(xianyu.ExtractAccountID(cookie))
		if myUID == "" {
			myUID = strings.TrimSpace(acctID)
		}
		syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_ = s.ConnMgr.WithClient(syncCtx, accID, func(cctx context.Context, cli *xianyu.XianyuLive) error {
			models, _, _, err := cli.ListUserMessages(cctx, convID, xianyu.MaxSafeJSTimestamp, 30)
			if err != nil {
				return err
			}
			discoveredOrderNo := strings.TrimSpace(orderNo)
			for _, rm := range models {
				nm := xianyu.NormalizeIMPaasMessage(rm, myUID)
				if nm == nil {
					continue
				}
				if nm.SessionID == "" {
					nm.SessionID = convID
				}
				if nm.OrderNo != "" && discoveredOrderNo == "" {
					discoveredOrderNo = nm.OrderNo
				}
				_, _ = xianyu.UpsertChatMessage(cctx, s.Store, accID, *nm, "sync")
			}
			nowStr := db.FormatUTCTime(db.NowUTC())
			_, _ = s.Store.DB.ExecContext(cctx, `
				UPDATE chat_conversations
				SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
				    order_no = CASE WHEN ? != '' THEN ? ELSE order_no END,
				    updated_at = ?
				WHERE account_id = ? AND conversation_id = ?
			`, accID, convID, discoveredOrderNo, discoveredOrderNo, nowStr, accID, convID)
			if discoveredOrderNo != "" || peerID != "" {
				xianyu.BackfillOrderConversationID(cctx, s.Store, accID, convID, discoveredOrderNo, peerID)
			}
			return nil
		})
	}
	xianyu.BackfillConversationLastMessage(ctx, s.Store, accID, convID)
}

func (s *Server) handleOpenConversation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		AccountID      int64  `json:"account_id"`
		ConversationID string `json:"conversation_id"`
		BuyerID        string `json:"buyer_id"`
		ItemID         string `json:"item_id"`
		OrderNo        string `json:"order_no"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	accID := body.AccountID
	convID := strings.TrimSpace(body.ConversationID)
	if idx := strings.IndexByte(convID, '@'); idx >= 0 {
		convID = strings.TrimSpace(convID[:idx])
	}
	buyerID := strings.TrimSpace(body.BuyerID)
	if idx := strings.IndexByte(buyerID, '@'); idx >= 0 {
		buyerID = strings.TrimSpace(buyerID[:idx])
	}
	itemID := strings.TrimSpace(body.ItemID)
	orderNo := strings.TrimSpace(body.OrderNo)

	if accID <= 0 {
		writeError(w, http.StatusBadRequest, "缺少有效的 account_id")
		return
	}
	if convID == "" && orderNo == "" && buyerID == "" {
		writeError(w, http.StatusBadRequest, "conversation_id、order_no、buyer_id 不能全部为空")
		return
	}

	// Lookup existing conversation by (account_id, conversation_id), else (account_id, order_no), else (account_id, buyer_id).
	var (
		foundID    int64
		foundCID   string
		foundBuyer string
		foundNick  string
		foundMsgCt int
		found      bool
	)
	lookupBy := func(where string, arg any) bool {
		err := s.Store.Reader().QueryRowContext(ctx, `
			SELECT id, conversation_id, buyer_id, buyer_nick, message_count
			FROM chat_conversations
			WHERE account_id = ? AND `+where+`
			ORDER BY last_message_at IS NULL, last_message_at DESC, id DESC
			LIMIT 1
		`, accID, arg).Scan(&foundID, &foundCID, &foundBuyer, &foundNick, &foundMsgCt)
		return err == nil && foundID > 0
	}
	if convID != "" && lookupBy("conversation_id = ?", convID) {
		found = true
	} else if orderNo != "" && lookupBy("order_no = ?", orderNo) {
		found = true
	} else if buyerID != "" && lookupBy("buyer_id = ?", buyerID) {
		found = true
	}

	if found {
		if convID == "" {
			convID = foundCID
		}
		if buyerID == "" {
			buyerID = foundBuyer
		}
	}

	if !found || foundMsgCt == 0 {
		if convID == "" && buyerID != "" && s.ConnMgr != nil {
			createCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			createdCID, err := s.ConnMgr.CreateSingleConversation(createCtx, accID, buyerID, itemID, orderNo)
			cancel()
			if err == nil && strings.TrimSpace(createdCID) != "" {
				convID = strings.TrimSpace(createdCID)
			}
		}

		if convID != "" {
			if err := xianyu.UpsertChatConversation(ctx, s.Store, accID, xianyu.NormalizedSession{
				ConversationID: convID,
				PeerID:         buyerID,
				ItemID:         itemID,
				OrderNo:        orderNo,
				Role:           "seller",
			}); err != nil {
				writeInternalError(w, r, "api", err)
				return
			}

			// Refresh found metadata after upsert (may have been enriched from orders/platform_items).
			_ = s.Store.DB.QueryRowContext(ctx, `
				SELECT id, buyer_id, buyer_nick FROM chat_conversations WHERE account_id = ? AND conversation_id = ?
			`, accID, convID).Scan(&foundID, &foundBuyer, &foundNick)
			if buyerID == "" {
				buyerID = foundBuyer
			}

			// Enrich buyer_nick / buyer_avatar via FetchIMUserInfo if still missing.
			if strings.TrimSpace(foundNick) == "" && buyerID != "" {
				if cookie, cErr := s.getAccountCookie(ctx, accID); cErr == nil && strings.TrimSpace(cookie) != "" {
					var mtopOpts *xianyu.MTOPOptions
					if s.ConnMgr != nil && s.ConnMgr.MTOPOpts != nil {
						cp := *s.ConnMgr.MTOPOpts
						cp.OnCookieUpdate = xianyu.MakeCookieUpdater(s.Store, accID)
						mtopOpts = &cp
					} else {
						mtopOpts = &xianyu.MTOPOptions{OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID)}
					}
					infoCtx, infoCancel := context.WithTimeout(ctx, 4*time.Second)
					nick, avatar := xianyu.FetchIMUserInfo(infoCtx, cookie, convID, buyerID, false, mtopOpts)
					infoCancel()
					if nick != "" || avatar != "" {
						nowStr := db.FormatUTCTime(db.NowUTC())
						_, _ = s.Store.DB.ExecContext(ctx, `
							UPDATE chat_conversations
							SET buyer_nick = CASE WHEN TRIM(COALESCE(buyer_nick, '')) = '' AND ? != '' THEN ? ELSE buyer_nick END,
							    buyer_avatar = CASE WHEN TRIM(COALESCE(buyer_avatar, '')) = '' AND ? != '' THEN ? ELSE buyer_avatar END,
							    updated_at = ?
							WHERE account_id = ? AND conversation_id = ?
						`, nick, nick, avatar, avatar, nowStr, accID, convID)
					}
				}
			}

			s.lazySyncConversationMessages(ctx, accID, convID, buyerID, orderNo)
		}
	}

	if foundID == 0 && convID != "" {
		_ = s.Store.DB.QueryRowContext(ctx, `
			SELECT id FROM chat_conversations WHERE account_id = ? AND conversation_id = ?
		`, accID, convID).Scan(&foundID)
	}
	if foundID == 0 {
		writeError(w, http.StatusNotFound, "会话不存在且无法创建")
		return
	}
	dto, _, _, _, _, err := s.lookupConversation(ctx, strconv.FormatInt(foundID, 10))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleListConversationMessages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	convDTO, convDBID, accID, convID, buyerID, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	beforeID := parseQueryInt64Ptr(r, "before")
	limit := parseQueryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	if beforeID == nil {
		forceSync := strings.TrimSpace(r.URL.Query().Get("sync")) == "1"
		var localCount, staleAudioCount int
		_ = s.Store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?`, accID, convID).Scan(&localCount)
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM messages
			WHERE account_id = ? AND conversation_id = ?
			  AND (
			    (content IN ('[语音]', '[语音消息]') AND (msg_type != 'audio' OR TRIM(COALESCE(payload_json, '')) IN ('', '{}')))
			    OR (msg_type = 'audio' AND TRIM(COALESCE(payload_json, '')) IN ('', '{}'))
			  )
		`, accID, convID).Scan(&staleAudioCount)

		needStateHydrate := false
		if !forceSync && localCount > 0 && staleAudioCount == 0 && s.ConnMgr != nil {
			var latestOutPayload string
			if qErr := s.Store.Reader().QueryRowContext(ctx, `
				SELECT COALESCE(payload_json, '{}')
				FROM messages
				WHERE account_id = ? AND conversation_id = ? AND direction = 'out'
				ORDER BY created_at DESC, id DESC LIMIT 1
			`, accID, convID).Scan(&latestOutPayload); qErr == nil && !strings.Contains(latestOutPayload, `"peer_read"`) {
				needStateHydrate = true
			}
			if !needStateHydrate {
				if lm, _ := convDTO["last_message"].(string); strings.TrimSpace(lm) == "[撤回了一条消息]" {
					var latestPayload, latestType string
					if qErr := s.Store.Reader().QueryRowContext(ctx, `
						SELECT COALESCE(payload_json, '{}'), COALESCE(msg_type, '')
						FROM messages
						WHERE account_id = ? AND conversation_id = ?
						ORDER BY created_at DESC, id DESC LIMIT 1
					`, accID, convID).Scan(&latestPayload, &latestType); qErr == nil && latestType != "withdraw" && !strings.Contains(latestPayload, `"recalled":true`) {
						needStateHydrate = true
					}
				}
			}
			if needStateHydrate && !s.allowAutoLazyChatSync(accID, convID, 25*time.Second) {
				needStateHydrate = false
			}
		}

		if forceSync || localCount == 0 || staleAudioCount > 0 || needStateHydrate {
			s.markAutoLazyChatSync(accID, convID)
			s.lazySyncConversationMessages(ctx, accID, convID, buyerID, "")
			if updatedDTO, _, _, _, _, lErr := s.lookupConversation(ctx, strconv.FormatInt(convDBID, 10)); lErr == nil {
				convDTO = updatedDTO
			}
		}
	}

	var beforeCreatedAt string
	if beforeID != nil {
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT created_at FROM messages WHERE id = ? AND account_id = ? AND conversation_id = ?
		`, *beforeID, accID, convID).Scan(&beforeCreatedAt)
	}

	queryMessages := func() ([]map[string]any, error) {
		conds := []string{"account_id = ?", "conversation_id = ?"}
		args := []any{accID, convID}
		if beforeID != nil {
			if strings.TrimSpace(beforeCreatedAt) != "" {
				conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
				args = append(args, beforeCreatedAt, beforeCreatedAt, *beforeID)
			} else {
				conds = append(conds, "id < ?")
				args = append(args, *beforeID)
			}
		}
		args = append(args, limit+1)

		rows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT id, account_id, conversation_id, sender_id, sender_nick, direction, content, msg_type,
			       COALESCE(payload_json, '{}'), COALESCE(source, ''), created_at
			FROM messages
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, args...)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()

		out := []map[string]any{}
		for rows.Next() {
			var (
				id, aID                   int64
				cID, senderID, senderNick string
				dir, content, msgType     string
				payloadJSON, source       string
				createdAt                 string
			)
			if rows.Scan(&id, &aID, &cID, &senderID, &senderNick, &dir, &content, &msgType, &payloadJSON, &source, &createdAt) == nil {
				payload := parsePayloadJSON(payloadJSON)
				if msgType != "audio" && extractAudioURLFromPayload(payload) != "" {
					if u, ok := payload["audio_url"].(string); ok && strings.TrimSpace(u) != "" {
						msgType = "audio"
						if dir == "system" {
							dir = "in"
						}
					}
				}
				recalled, _ := payload["recalled"].(bool)
				if msgType == "withdraw" {
					recalled = true
				}
				dto := map[string]any{
					"id":              id,
					"account_id":      aID,
					"conversation_id": cID,
					"conversation_pk": convDBID,
					"sender_id":       senderID,
					"sender_nick":     senderNick,
					"direction":       dir,
					"content":         content,
					"msg_type":        msgType,
					"payload":         payload,
					"recalled":        recalled,
					"auto":            source == "auto",
					"created_at":      createdAt,
				}
				if pr, ok := payload["peer_read"].(bool); ok {
					dto["peer_read"] = pr
				}
				out = append(out, dto)
			}
		}
		return out, nil
	}

	items, err := queryMessages()
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	historyComplete, _ := convDTO["history_complete"].(bool)
	if beforeID != nil && len(items) == 0 && !historyComplete && s.ConnMgr != nil && strings.TrimSpace(beforeCreatedAt) != "" {
		if parsedTime, pErr := db.ParseUTCTime(beforeCreatedAt); pErr == nil {
			cursorMs := parsedTime.UTC().UnixMilli()
			var acctID, cookie string
			_ = s.Store.Reader().QueryRowContext(ctx, `SELECT account_id, cookie FROM accounts WHERE id = ?`, accID).Scan(&acctID, &cookie)
			if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
				cookie = opened
			}
			myUID := strings.TrimSpace(xianyu.ExtractAccountID(cookie))
			if myUID == "" {
				myUID = strings.TrimSpace(acctID)
			}
			syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_ = s.ConnMgr.WithClient(syncCtx, accID, func(cctx context.Context, cli *xianyu.XianyuLive) error {
				models, _, lwpHasMore, lErr := cli.ListUserMessages(cctx, convID, cursorMs, 30)
				if lErr != nil {
					return lErr
				}
				for _, rm := range models {
					nm := xianyu.NormalizeIMPaasMessage(rm, myUID)
					if nm == nil {
						continue
					}
					if nm.SessionID == "" {
						nm.SessionID = convID
					}
					_, _ = xianyu.UpsertChatMessage(cctx, s.Store, accID, *nm, "history")
				}
				nowStr := db.FormatUTCTime(db.NowUTC())
				if !lwpHasMore {
					_, _ = s.Store.DB.ExecContext(cctx, `
						UPDATE chat_conversations
						SET history_complete = 1,
						    message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
						    updated_at = ?
						WHERE account_id = ? AND conversation_id = ?
					`, accID, convID, nowStr, accID, convID)
				} else {
					_, _ = s.Store.DB.ExecContext(cctx, `
						UPDATE chat_conversations
						SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
						    updated_at = ?
						WHERE account_id = ? AND conversation_id = ?
					`, accID, convID, nowStr, accID, convID)
				}
				return nil
			})
			cancel()
			if updatedDTO, _, _, _, _, lErr := s.lookupConversation(ctx, strconv.FormatInt(convDBID, 10)); lErr == nil {
				convDTO = updatedDTO
				historyComplete, _ = convDTO["history_complete"].(bool)
			}
			if reloaded, rErr := queryMessages(); rErr == nil {
				items = reloaded
			}
		}
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	} else if !historyComplete && len(items) > 0 && s.ConnMgr != nil {
		hasMore = true
	}
	// Reverse to chronological ASC
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	var nextBefore any = nil
	if len(items) > 0 {
		nextBefore = items[0]["id"]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":        items,
		"has_more":     hasMore,
		"next_before":  nextBefore,
		"conversation": convDTO,
	})
}

func (s *Server) allowAutoLazyChatSync(accID int64, convID string, cooldown time.Duration) bool {
	if s == nil {
		return false
	}
	key := fmt.Sprintf("%d:%s", accID, strings.TrimSpace(convID))
	s.lazyChatMu.Lock()
	defer s.lazyChatMu.Unlock()
	if s.lastLazyChatSync == nil {
		s.lastLazyChatSync = make(map[string]time.Time)
	}
	if last, ok := s.lastLazyChatSync[key]; ok && time.Since(last) < cooldown {
		return false
	}
	return true
}

func (s *Server) markAutoLazyChatSync(accID int64, convID string) {
	if s == nil {
		return
	}
	key := fmt.Sprintf("%d:%s", accID, strings.TrimSpace(convID))
	s.lazyChatMu.Lock()
	if s.lastLazyChatSync == nil {
		s.lastLazyChatSync = make(map[string]time.Time)
	}
	s.lastLazyChatSync[key] = time.Now()
	s.lazyChatMu.Unlock()
}

func (s *Server) handleMarkConversationRead(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, convDBID, accID, convID, _, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE chat_conversations SET unread_count = 0, last_read_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, convDBID)

	if s.ConnMgr != nil && accID > 0 && strings.TrimSpace(convID) != "" {
		reader := s.Store.Reader()
		var lastExtID string
		if lRows, lErr := reader.QueryContext(ctx, `
			SELECT external_id FROM messages
			WHERE account_id = ? AND conversation_id = ?
			ORDER BY created_at DESC, id DESC LIMIT 10
		`, accID, convID); lErr == nil {
			for lRows.Next() {
				var ext string
				if lRows.Scan(&ext) == nil && strings.TrimSpace(ext) != "" && !xianyu.IsSyntheticExternalID(ext) {
					lastExtID = strings.TrimSpace(ext)
					break
				}
			}
			_ = lRows.Close()
		}
		var unreadInIDs []string
		if inRows, inErr := reader.QueryContext(ctx, `
			SELECT external_id FROM messages
			WHERE account_id = ? AND conversation_id = ? AND direction = 'in'
			  AND COALESCE(payload_json, '{}') NOT LIKE '%"self_read":true%'
			ORDER BY created_at DESC, id DESC LIMIT 20
		`, accID, convID); inErr == nil {
			for inRows.Next() {
				var ext string
				if inRows.Scan(&ext) == nil && strings.TrimSpace(ext) != "" && !xianyu.IsSyntheticExternalID(ext) {
					unreadInIDs = append(unreadInIDs, strings.TrimSpace(ext))
				}
			}
			_ = inRows.Close()
		}
		if lastExtID != "" || len(unreadInIDs) > 0 {
			go func(aID int64, cID, lastID string, inIDs []string) {
				bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				s.ConnMgr.TryMarkReadActive(bgCtx, aID, cID, lastID, inIDs)
			}(accID, convID, lastExtID, unreadInIDs)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRecallChatMessage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	msgID, err := parsePathInt64(r, "id")
	if err != nil || msgID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的消息 ID")
		return
	}
	var (
		accID                                  int64
		convID, extID, dir, content, msgType   string
		payloadJSON, createdAtRaw              string
	)
	if qErr := s.Store.Reader().QueryRowContext(ctx, `
		SELECT account_id, conversation_id, COALESCE(external_id, ''), COALESCE(direction, ''),
		       COALESCE(content, ''), COALESCE(msg_type, ''), COALESCE(payload_json, '{}'), COALESCE(created_at, '')
		FROM messages WHERE id = ?
	`, msgID).Scan(&accID, &convID, &extID, &dir, &content, &msgType, &payloadJSON, &createdAtRaw); qErr != nil {
		writeError(w, http.StatusNotFound, "消息不存在")
		return
	}
	if dir != "out" {
		writeError(w, http.StatusBadRequest, "仅支持撤回自己发送的消息")
		return
	}
	payload := parsePayloadJSON(payloadJSON)
	if already, _ := payload["recalled"].(bool); already || msgType == "withdraw" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recalled": true, "message": "消息已撤回"})
		return
	}
	if parsedAt, pErr := db.ParseUTCTime(createdAtRaw); pErr == nil {
		if time.Since(parsedAt) > 125*time.Second {
			writeError(w, http.StatusBadRequest, "发送超过 2 分钟的消息闲鱼不支持撤回")
			return
		}
	}
	if s.ConnMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "IM 连接管理器未启动")
		return
	}

	resolvePlatformID := func(eID string, p map[string]any) string {
		eID = strings.TrimSpace(eID)
		if eID != "" && !xianyu.IsSyntheticExternalID(eID) {
			return eID
		}
		if srv, ok := p["server_msg_id"].(string); ok && strings.TrimSpace(srv) != "" && !xianyu.IsSyntheticExternalID(srv) {
			return strings.TrimSpace(srv)
		}
		return ""
	}
	platformMsgID := resolvePlatformID(extID, payload)
	if platformMsgID == "" && convID != "" {
		s.lazySyncConversationMessages(ctx, accID, convID, "", "")
		if s.Store.Reader().QueryRowContext(ctx, `SELECT COALESCE(external_id, ''), COALESCE(payload_json, '{}') FROM messages WHERE id = ?`, msgID).Scan(&extID, &payloadJSON) == nil {
			payload = parsePayloadJSON(payloadJSON)
			platformMsgID = resolvePlatformID(extID, payload)
		}
	}
	if platformMsgID == "" {
		writeError(w, http.StatusBadRequest, "未获取到平台消息 ID，请稍后刷新重试")
		return
	}

	if rErr := s.ConnMgr.RecallMessage(ctx, accID, convID, platformMsgID, content); rErr != nil {
		writeError(w, http.StatusBadGateway, rErr.Error())
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	payload["recalled"] = true
	payload["recalled_at"] = nowStr
	if b, mErr := json.Marshal(payload); mErr == nil && len(b) > 0 {
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, string(b), msgID)
	}
	if convID != "" {
		var latestID int64
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT id FROM messages WHERE account_id = ? AND conversation_id = ?
			ORDER BY created_at DESC, id DESC LIMIT 1
		`, accID, convID).Scan(&latestID)
		if latestID == msgID {
			_, _ = s.Store.DB.ExecContext(ctx, `
				UPDATE chat_conversations SET last_message = '[撤回了一条消息]', updated_at = ?
				WHERE account_id = ? AND conversation_id = ?
			`, nowStr, accID, convID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recalled": true, "message": "消息已撤回"})
}

func (s *Server) handleMarkAllConversationsRead(w http.ResponseWriter, r *http.Request) {
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(r.Context(), `UPDATE chat_conversations SET unread_count = 0, last_read_at = ?, updated_at = ? WHERE unread_count > 0`, nowStr, nowStr)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleReplyConversation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, convDBID, accID, convID, buyerID, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	var body struct {
		Content string `json:"content"`
		DryRun  bool   `json:"dry_run"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Content) == "" {
		writeError(w, http.StatusBadRequest, "回复内容不能为空")
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dry_run": true, "message": "回复预览成功"})
		return
	}
	if s.ConnMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "IM 连接管理器未启动")
		return
	}
	serverMsgID, err := s.ConnMgr.SendTextWithID(ctx, accID, convID, buyerID, body.Content)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	extID := strings.TrimSpace(serverMsgID)
	if extID == "" {
		extID = "manual-" + xianyu.GenerateUUID()
	}
	_, _ = xianyu.UpsertChatMessage(ctx, s.Store, accID, xianyu.NormalizedMessage{
		ExternalID: extID,
		SessionID:  convID,
		SenderID:   "me",
		Direction:  "out",
		Content:    body.Content,
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &nowUTC,
	}, "manual")
	_, _ = s.Store.DB.ExecContext(ctx, `
		UPDATE chat_conversations
		SET last_message = ?, last_message_at = ?, last_message_direction = 'out', unread_count = 0,
		    message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
		    updated_at = ?
		WHERE id = ?
	`, body.Content, nowStr, accID, convID, nowStr, convDBID)
	until, _ := xianyu.MarkConversationAIPausedByTakeover(ctx, s.Store, accID, convID, nowUTC)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"message":         "回复已发送",
		"ai_paused":       until != nil,
		"ai_paused_until": db.FormatUTCTimePtr(until),
	})
}

func (s *Server) handlePauseConversationAI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, convDBID, accID, convID, _, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	var body struct {
		Paused  bool `json:"paused"`
		Minutes *int `json:"minutes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	mins := 0
	if body.Minutes != nil {
		mins = *body.Minutes
	}
	until, err := xianyu.SetConversationAIPause(ctx, s.Store, accID, convID, body.Paused, mins, db.NowUTC())
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"id":              convDBID,
		"conversation_id": convID,
		"paused":          body.Paused,
		"ai_paused":       until != nil,
		"ai_paused_until": db.FormatUTCTimePtr(until),
	})
}

func (s *Server) handleStartChatSync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID *int64 `json:"account_id"`
		Mode      string `json:"mode"`
	}
	_ = decodeJSON(r, &body)
	if body.Mode == "" {
		body.Mode = "history"
	}

	ctx := r.Context()
	query := `SELECT id, account_id, cookie FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''`
	args := []any{}
	if body.AccountID != nil && *body.AccountID > 0 {
		query += ` AND id = ?`
		args = append(args, *body.AccountID)
	}
	rows, err := s.Store.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	var targetAccountIDs []int64
	for rows.Next() {
		var dbID int64
		var accKey, cookie string
		if rows.Scan(&dbID, &accKey, &cookie) == nil && dbID > 0 {
			targetAccountIDs = append(targetAccountIDs, dbID)
		}
	}
	_ = rows.Close()

	started := []int64{}
	alreadyRunning := []int64{}
	for _, dbID := range targetAccountIDs {
		s.chatSyncMu.Lock()
		if _, running := s.chatSyncCancel[dbID]; running {
			alreadyRunning = append(alreadyRunning, dbID)
			s.chatSyncMu.Unlock()
			continue
		}
		syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		s.chatSyncCancel[dbID] = cancel
		s.chatSyncMu.Unlock()
		started = append(started, dbID)

		nowStr := db.FormatUTCTime(db.NowUTC())
		_, _ = s.Store.DB.ExecContext(ctx, `
			INSERT INTO chat_sync_states
			(account_id, status, mode, phase, conversations_total, conversations_done, messages_imported, messages_skipped, error, started_at, updated_at, created_at)
			VALUES (?, 'running', ?, 'sessions', 0, 0, 0, 0, '', ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET status = 'running', mode = excluded.mode, phase = 'sessions', error = '', started_at = excluded.started_at, updated_at = excluded.updated_at
		`, dbID, body.Mode, nowStr, nowStr, nowStr)

		go func(id int64, mode string, cctx context.Context, stop context.CancelFunc) {
			defer func() {
				stop()
				s.chatSyncMu.Lock()
				delete(s.chatSyncCancel, id)
				s.chatSyncMu.Unlock()
			}()
			if _, _, err := xianyu.SyncAccountChats(cctx, s.Store, s.ConnMgr, s.RiskGuard, id, mode); err != nil {
				log.Printf("[chat] sync account=%d mode=%s error: %v", id, mode, err)
			}
		}(dbID, body.Mode, syncCtx, cancel)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"started":         started,
		"already_running": alreadyRunning,
		"states":          s.loadChatSyncStates(ctx, body.AccountID),
	})
}

func (s *Server) handleChatSyncStatus(w http.ResponseWriter, r *http.Request) {
	accID := parseQueryInt64Ptr(r, "account_id")
	writeJSON(w, http.StatusOK, map[string]any{
		"items": s.loadChatSyncStates(r.Context(), accID),
	})
}

func (s *Server) handleCancelChatSync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID int64 `json:"account_id"`
	}
	_ = decodeJSON(r, &body)
	s.chatSyncMu.Lock()
	if cancel, ok := s.chatSyncCancel[body.AccountID]; ok {
		cancel()
		delete(s.chatSyncCancel, body.AccountID)
	}
	s.chatSyncMu.Unlock()
	_, _ = s.Store.DB.ExecContext(r.Context(), `UPDATE chat_sync_states SET status = 'cancelled', updated_at = ? WHERE account_id = ?`, db.FormatUTCTime(db.NowUTC()), body.AccountID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) loadChatSyncStates(ctx context.Context, accID *int64) []map[string]any {
	where := ""
	args := []any{}
	if accID != nil {
		where = "WHERE account_id = ?"
		args = append(args, *accID)
	}
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT account_id, status, mode, phase, conversations_total, conversations_done,
		       messages_imported, messages_skipped, started_at, finished_at, last_success_at,
		       last_incremental_at, error, risk_paused_until
		FROM chat_sync_states `+where+` ORDER BY account_id ASC
	`, args...)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var (
			id                        int64
			status, mode, phase       string
			cTotal, cDone, mImp, mSkp int
			startedAt, finishedAt     sql.NullString
			lastSucc, lastInc         sql.NullString
			errMsg                    string
			riskUntil                 sql.NullString
		)
		if rows.Scan(
			&id, &status, &mode, &phase, &cTotal, &cDone, &mImp, &mSkp,
			&startedAt, &finishedAt, &lastSucc, &lastInc, &errMsg, &riskUntil,
		) != nil {
			continue
		}
		pct := 0
		if cTotal > 0 {
			pct = (cDone * 100) / cTotal
		} else if status == "done" {
			pct = 100
		}
		out = append(out, map[string]any{
			"account_id":          id,
			"status":              status,
			"mode":                mode,
			"phase":               phase,
			"conversations_total": cTotal,
			"conversations_done":  cDone,
			"messages_imported":   mImp,
			"messages_skipped":    mSkp,
			"percent":             pct,
			"started_at":          nullStrPtr(startedAt.String),
			"finished_at":         nullStrPtr(finishedAt.String),
			"last_success_at":     nullStrPtr(lastSucc.String),
			"last_incremental_at": nullStrPtr(lastInc.String),
			"error":               errMsg,
			"risk_paused_until":   nullStrPtr(riskUntil.String),
		})
	}
	return out
}

// TriggerIncrementalChatSync starts a non-blocking incremental chat sync for accountDBID if not already running.
func (s *Server) TriggerIncrementalChatSync(accountDBID int64) {
	if s == nil || s.Store == nil || accountDBID <= 0 {
		return
	}
	s.chatSyncMu.Lock()
	if _, running := s.chatSyncCancel[accountDBID]; running {
		s.chatSyncMu.Unlock()
		return
	}
	syncCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	s.chatSyncCancel[accountDBID] = cancel
	s.chatSyncMu.Unlock()

	go func() {
		defer func() {
			cancel()
			s.chatSyncMu.Lock()
			delete(s.chatSyncCancel, accountDBID)
			s.chatSyncMu.Unlock()
		}()
		if _, _, err := xianyu.SyncAccountChats(syncCtx, s.Store, s.ConnMgr, s.RiskGuard, accountDBID, "incremental"); err != nil {
			log.Printf("[chat] incremental sync account=%d error: %v", accountDBID, err)
		}
	}()
}

// HandleLiveWSFrame processes a live Goofish LWP WebSocket push frame:
// persists message & conversation, backfills order conversation_id, triggers paid-order sync/fulfillment,
// and executes enabled auto-reply rules.
func (s *Server) HandleLiveWSFrame(ctx context.Context, accountDBID int64, frame map[string]any) {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return
	}

	// 0. Apply non-message live state events (40103 peer_read, 40104 recall, 40004/40102 self_read).
	if stateEvents := xianyu.ExtractWSStateEvents(frame); len(stateEvents) > 0 {
		var acctID, ck string
		_ = s.Store.Reader().QueryRowContext(ctx, `SELECT account_id, cookie FROM accounts WHERE id = ?`, accountDBID).Scan(&acctID, &ck)
		if opened, decErr := s.Store.OpenCookie(ck); decErr == nil {
			ck = opened
		}
		myUID := strings.TrimSpace(acctID)
		if myUID == "" {
			myUID = xianyu.ExtractAccountID(ck)
		}
		xianyu.ApplyWSStateEvents(ctx, s.Store, accountDBID, myUID, stateEvents)
		s.invalidateReadCache()
	}

	ev := xianyu.ExtractChatEvent(frame)
	if ev == nil || strings.TrimSpace(ev.ConversationID) == "" {
		return
	}

	var acctID, nickname, cookie string
	var autoReply, autoDelivery bool
	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT account_id, nickname, cookie, auto_reply, auto_delivery
		FROM accounts WHERE id = ?
	`, accountDBID).Scan(&acctID, &nickname, &cookie, &autoReply, &autoDelivery); err != nil {
		return
	}
	if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
		cookie = opened
	} else {
		slog.Warn("handleLiveWSFrame decrypt account cookie failed", "account_id", accountDBID, "error", decErr)
		cookie = ""
	}

	myUID := strings.TrimSpace(acctID)
	if myUID == "" {
		myUID = xianyu.ExtractAccountID(cookie)
	}
	isMe := myUID != "" && ev.SenderID == myUID

	peerID := ""
	if !isMe {
		peerID = ev.SenderID
	} else {
		for _, r := range ev.Receivers {
			if r != "" && r != myUID {
				peerID = r
				break
			}
		}
		if peerID == "" {
			_ = s.Store.Reader().QueryRowContext(ctx, `
				SELECT buyer_id FROM chat_conversations WHERE account_id = ? AND conversation_id = ?
			`, accountDBID, ev.ConversationID).Scan(&peerID)
		}
	}

	msgType := ev.MsgType
	if msgType == "" {
		msgType = "text"
	}
	direction := "system"
	if msgType == "text" || msgType == "image" || msgType == "video" || msgType == "audio" {
		if isMe {
			direction = "out"
		} else {
			direction = "in"
		}
	}

	nowUTC := db.NowUTC()
	msgTime := nowUTC
	if t := xianyu.MSToTime(ev.TimestampMS); t != nil {
		msgTime = *t
	}
	extID := ev.ExternalID
	if extID == "" {
		extID = "live-" + xianyu.GenerateUUID()
	}
	senderNick := ev.BuyerName
	if isMe && nickname != "" {
		senderNick = nickname
	}

	msgPayload := ev.Payload
	if direction == "out" && msgType != "withdraw" {
		cp := make(map[string]any, len(ev.Payload)+1)
		for k, v := range ev.Payload {
			cp[k] = v
		}
		if ev.HasReadStatus && ev.UnreadCount != nil {
			cp["peer_read"] = *ev.UnreadCount <= 0
		} else {
			cp["peer_read"] = false
		}
		msgPayload = cp
	}

	inserted, _ := xianyu.UpsertChatMessage(ctx, s.Store, accountDBID, xianyu.NormalizedMessage{
		ExternalID:   extID,
		CandidateIDs: ev.CandidateIDs,
		SessionID:    ev.ConversationID,
		SenderID:     ev.SenderID,
		SenderNick:   senderNick,
		ItemID:       ev.ItemID,
		OrderNo:      ev.OrderID,
		Direction:    direction,
		Content:      ev.Content,
		Type:         msgType,
		Payload:      msgPayload,
		CreatedAt:    &msgTime,
	}, "live")

	// Upsert chat_conversations with unread tracking (increment on "in", reset 0 on "out").
	var prevUnread int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT unread_count FROM chat_conversations WHERE account_id = ? AND conversation_id = ?
	`, accountDBID, ev.ConversationID).Scan(&prevUnread)
	newUnread := prevUnread
	if direction == "in" && inserted {
		newUnread = prevUnread + 1
	} else if direction == "out" {
		newUnread = 0
	}

	peerNick := ""
	if !isMe {
		peerNick = ev.BuyerName
	}
	_ = xianyu.UpsertChatConversation(ctx, s.Store, accountDBID, xianyu.NormalizedSession{
		ConversationID:       ev.ConversationID,
		PeerID:               peerID,
		PeerNick:             peerNick,
		ItemID:               ev.ItemID,
		LastMessage:          ev.Content,
		LastMessageAt:        &msgTime,
		LastMessageDirection: direction,
		OrderNo:              ev.OrderID,
		Unread:               newUnread,
	})
	xianyu.BackfillOrderConversationID(ctx, s.Store, accountDBID, ev.ConversationID, ev.OrderID, peerID)
	s.EmitEvent("chat.message", map[string]any{
		"account_id":      accountDBID,
		"conversation_id": ev.ConversationID,
		"direction":       direction,
		"msg_type":        msgType,
		"content":         ev.Content,
		"sender_id":       ev.SenderID,
		"buyer_nick":      peerNick,
		"order_no":        ev.OrderID,
	})
	if inserted && direction == "out" {
		s.ensureAICSSchema(ctx)
		xianyu.MaybePauseConversationOnManualOut(ctx, s.Store, accountDBID, xianyu.NormalizedMessage{
			ExternalID: extID,
			SessionID:  ev.ConversationID,
			SenderID:   ev.SenderID,
			Direction:  direction,
			Content:    ev.Content,
			Type:       msgType,
			CreatedAt:  &msgTime,
		}, "live", msgTime)
	}

	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg != nil && s.Cfg.AutomationEnabled)

	// 0. Buyer rated tip -> persist orders.buyer_rated_at for post-rating gift automation.
	if inserted && xianyu.IsBuyerRatedTip(ev.Content) {
		nowStr := db.FormatUTCTime(db.NowUTC())
		if ev.OrderID != "" {
			_, _ = s.Store.DB.ExecContext(ctx, `
				UPDATE orders SET buyer_rated_at = COALESCE(buyer_rated_at, ?), updated_at = ?
				WHERE account_id = ? AND order_no = ?
			`, nowStr, nowStr, accountDBID, strings.TrimSpace(ev.OrderID))
		} else if ev.ConversationID != "" {
			_, _ = s.Store.DB.ExecContext(ctx, `
				UPDATE orders SET buyer_rated_at = COALESCE(buyer_rated_at, ?), updated_at = ?
				WHERE account_id = ? AND conversation_id = ? AND LOWER(status) IN ('completed', '交易成功', 'shipped')
			`, nowStr, nowStr, accountDBID, strings.TrimSpace(ev.ConversationID))
		}
	}

	// 0.5 Two-stage bargain Stage 1 ("我已小刀，待刀成"): NEVER ship cards; optionally call freeshipping once!
	if inserted && xianyu.IsBargainPendingCard(ev.Content, ev.Payload) {
		bOrderNo := strings.TrimSpace(ev.OrderID)
		bItemID := strings.TrimSpace(ev.ItemID)
		bBuyerID := strings.TrimSpace(peerID)
		bConvID := strings.TrimSpace(ev.ConversationID)
		bCookie := strings.TrimSpace(cookie)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = db.EnsureP3Migrations(bgCtx, s.Store.DB)
			if bOrderNo == "" && bConvID != "" {
				_ = s.Store.Reader().QueryRowContext(bgCtx, `
					SELECT COALESCE(order_no, '') FROM orders WHERE account_id = ? AND conversation_id = ? ORDER BY id DESC LIMIT 1
				`, accountDBID, bConvID).Scan(&bOrderNo)
				bOrderNo = strings.TrimSpace(bOrderNo)
			}
			if bOrderNo != "" {
				_, _ = s.Store.DB.ExecContext(bgCtx, `
					UPDATE orders SET bargain_stage = 'pending_knife', updated_at = ?
					WHERE account_id = ? AND order_no = ? AND COALESCE(bargain_stage, '') = ''
				`, db.FormatUTCTime(db.NowUTC()), accountDBID, bOrderNo)
			}
			if !autoEnabled || bCookie == "" || bOrderNo == "" {
				return
			}
			var autoFreeship int
			_ = s.Store.Reader().QueryRowContext(bgCtx, `SELECT COALESCE(auto_freeship, 0) FROM accounts WHERE id = ?`, accountDBID).Scan(&autoFreeship)
			if autoFreeship == 0 {
				return
			}
			if bItemID == "" {
				_ = s.Store.Reader().QueryRowContext(bgCtx, `SELECT COALESCE(item_id, '') FROM orders WHERE account_id = ? AND order_no = ? LIMIT 1`, accountDBID, bOrderNo).Scan(&bItemID)
			}
			if bBuyerID == "" {
				_ = s.Store.Reader().QueryRowContext(bgCtx, `SELECT COALESCE(buyer_id, '') FROM orders WHERE account_id = ? AND order_no = ? LIMIT 1`, accountDBID, bOrderNo).Scan(&bBuyerID)
			}
			if bItemID == "" || bBuyerID == "" {
				return
			}
			runKey := fmt.Sprintf("bargain_freeship:%d:%s", accountDBID, bOrderNo)
			claimed, cErr := s.Store.ClaimAutomationRun(bgCtx, db.AutomationRun{
				RunKey:    runKey,
				TaskType:  "bargain_freeship",
				AccountID: accountDBID,
				TargetID:  bOrderNo,
				Status:    "claimed",
				Message:   "收到「待刀成」卡片，准备执行二人小刀自动免拼",
			})
			if cErr != nil || !claimed {
				return
			}
			start := time.Now()
			res := xianyu.FreeShippingBargain(bgCtx, bCookie, bOrderNo, bItemID, bBuyerID, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accountDBID),
				RiskGuard:      s.RiskGuard,
				AccountDBID:    accountDBID,
				IsWrite:        true,
			})
			durMs := time.Since(start).Milliseconds()
			if res != nil && res.Success {
				_, _ = s.Store.DB.ExecContext(bgCtx, `UPDATE orders SET bargain_stage = 'freeship_done', updated_at = ? WHERE account_id = ? AND order_no = ?`, db.FormatUTCTime(db.NowUTC()), accountDBID, bOrderNo)
				_ = s.Store.RecordAutomationRun(bgCtx, db.AutomationRun{
					RunKey:     runKey,
					TaskType:   "bargain_freeship",
					AccountID:  accountDBID,
					TargetID:   bOrderNo,
					Status:     "success",
					Message:    res.Message,
					DurationMs: durMs,
				})
			} else {
				errMsg := "免拼失败"
				if res != nil && res.Message != "" {
					errMsg = res.Message
				}
				_ = s.Store.RecordAutomationRun(bgCtx, db.AutomationRun{
					RunKey:     runKey,
					TaskType:   "bargain_freeship",
					AccountID:  accountDBID,
					TargetID:   bOrderNo,
					Status:     "failed",
					Message:    errMsg,
					DurationMs: durMs,
				})
			}
		}()
		return
	}

	// 1. Order / Paid event -> hydrate order detail and auto-fulfill if eligible.
	if ev.OrderID != "" || ev.IsPaidEvent {
		orderNo := strings.TrimSpace(ev.OrderID)
		isPaidEvent := ev.IsPaidEvent
		convID := strings.TrimSpace(ev.ConversationID)
		buyerID := strings.TrimSpace(peerID)
		buyerNick := strings.TrimSpace(peerNick)
		itemID := strings.TrimSpace(ev.ItemID)
		ck := strings.TrimSpace(cookie)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if ck == "" {
				return
			}
			var mtopOpts *xianyu.MTOPOptions
			if s.ConnMgr != nil && s.ConnMgr.MTOPOpts != nil {
				cp := *s.ConnMgr.MTOPOpts
				cp.OnCookieUpdate = xianyu.MakeCookieUpdater(s.Store, accountDBID)
				mtopOpts = &cp
			} else {
				mtopOpts = &xianyu.MTOPOptions{OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accountDBID)}
			}

			// If a live payment push frame arrived without an embedded order_no, resolve it from
			// chat_conversations, recent local orders, or MTOP NOT_SHIP list so no paid push is dropped.
			if orderNo == "" && isPaidEvent {
				if convID != "" {
					_ = s.Store.Reader().QueryRowContext(bgCtx, `
						SELECT COALESCE(order_no, '') FROM chat_conversations
						WHERE account_id = ? AND conversation_id = ? AND TRIM(COALESCE(order_no, '')) != ''
						LIMIT 1
					`, accountDBID, convID).Scan(&orderNo)
					orderNo = strings.TrimSpace(orderNo)
				}
				if orderNo == "" && convID != "" {
					_ = s.Store.Reader().QueryRowContext(bgCtx, `
						SELECT order_no FROM orders
						WHERE account_id = ? AND conversation_id = ?
						ORDER BY id DESC LIMIT 1
					`, accountDBID, convID).Scan(&orderNo)
					orderNo = strings.TrimSpace(orderNo)
				}
				if orderNo == "" && buyerID != "" {
					_ = s.Store.Reader().QueryRowContext(bgCtx, `
						SELECT order_no FROM orders
						WHERE account_id = ? AND buyer_id = ?
						ORDER BY id DESC LIMIT 1
					`, accountDBID, buyerID).Scan(&orderNo)
					orderNo = strings.TrimSpace(orderNo)
				}
				if orderNo == "" {
					if soldPage := xianyu.FetchMerchantSoldPage(bgCtx, ck, "NOT_SHIP", 1, 20, nil, mtopOpts); soldPage != nil && soldPage.Success {
						for _, cand := range soldPage.Orders {
							if !cand.IsSeller || cand.OrderNo == "" {
								continue
							}
							if (convID != "" && cand.ConversationID == convID) ||
								(buyerID != "" && cand.BuyerID == buyerID) ||
								(itemID != "" && cand.ItemID == itemID) {
								orderNo = cand.OrderNo
								break
							}
						}
					}
				}
			}
			if orderNo == "" {
				return
			}

			det := xianyu.FetchOrderDetail(bgCtx, ck, orderNo, mtopOpts)
			// Guard against sub-second MTOP eventual-consistency lag immediately after Alipay payment push.
			if isPaidEvent && (det == nil || !det.Success || (!det.CanShip && !det.IsCompleted)) && bgCtx.Err() == nil {
				timer := time.NewTimer(700 * time.Millisecond)
				select {
				case <-bgCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if retryDet := xianyu.FetchOrderDetail(bgCtx, ck, orderNo, mtopOpts); retryDet != nil && retryDet.Success {
					det = retryDet
				}
			}

			var node xianyu.OrderNode
			hasNode := false
			if det != nil && det.Success {
				if !det.IsSeller {
					return
				}
				node = det.OrderNode
				hasNode = true
			} else if batch := xianyu.FetchMerchantSoldPage(bgCtx, ck, "ALL", 1, 1, []string{orderNo}, mtopOpts); batch != nil && batch.Success && len(batch.Orders) > 0 {
				if !batch.Orders[0].IsSeller {
					return
				}
				node = batch.Orders[0]
				hasNode = true
			}
			if !hasNode {
				return
			}

			if node.ConversationID == "" {
				node.ConversationID = convID
			}
			if node.BuyerID == "" {
				node.BuyerID = buyerID
			}
			if node.BuyerNick == "" {
				node.BuyerNick = buyerNick
			}
			if node.ItemID == "" {
				node.ItemID = itemID
			}
			ord, _, err := xianyu.UpsertSyncedOrder(bgCtx, s.Store, accountDBID, node, "ws", false)
			if err != nil || ord == nil {
				return
			}
			if xianyu.ClassifyOrderStatusBucket(ord.Status) == "pending_pay" {
				if repriced, rMsg := xianyu.MaybeAutoRepricePendingOrder(bgCtx, s.Store, s.RiskGuard, accountDBID, ord, ck, mtopOpts); repriced {
					log.Printf("[ws] auto-repriced pending order %s: %s", ord.OrderNo, rMsg)
				}
			}
			s.EmitEvent("order.updated", map[string]any{
				"account_id": accountDBID,
				"order_id":   ord.ID,
				"order_no":   ord.OrderNo,
				"status":     ord.Status,
				"amount":     ord.Amount,
				"item_title": ord.ItemTitle,
			})

			curAutoEnabled, _ := s.Store.IsAutomationEnabled(bgCtx, s.Cfg != nil && s.Cfg.AutomationEnabled)
			var curAutoDelivery = autoDelivery
			_ = s.Store.Reader().QueryRowContext(bgCtx, `SELECT auto_delivery FROM accounts WHERE id = ?`, accountDBID).Scan(&curAutoDelivery)
			if curAutoEnabled && curAutoDelivery && s.FulfillSvc != nil && xianyu.ShouldTriggerAutoFulfill(ord) {
				fulfillCtx, fulfillCancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer fulfillCancel()
				rec, fErr := s.FulfillSvc.Fulfill(fulfillCtx, ord.ID, fulfillment.FulfillOptions{
					Actor: "system_ws",
				})
				if fErr != nil {
					log.Printf("[ws] auto-fulfill order %s failed: %v", ord.OrderNo, fErr)
				}
				fStatus := "failed"
				fErrStr := ""
				if rec != nil && rec.Status != "" {
					fStatus = rec.Status
					fErrStr = rec.Error
				} else if fErr != nil {
					fErrStr = fErr.Error()
				}
				var latestOrderStatus = ord.Status
				_ = s.Store.Reader().QueryRowContext(fulfillCtx, `SELECT status FROM orders WHERE id = ?`, ord.ID).Scan(&latestOrderStatus)
				s.EmitEvent("fulfillment.updated", map[string]any{
					"account_id": accountDBID,
					"order_id":   ord.ID,
					"order_no":   ord.OrderNo,
					"status":     fStatus,
					"error":      fErrStr,
				})
				s.EmitEvent("order.updated", map[string]any{
					"account_id":         accountDBID,
					"order_id":           ord.ID,
					"order_no":           ord.OrderNo,
					"status":             latestOrderStatus,
					"fulfillment_status": fStatus,
				})
			}
		}()
	}

	// 2. Auto-reply pipeline (human takeover pause -> loop guard -> first_consult -> keyword rules -> ext agent -> AI Smart CS + guardrails).
	if inserted && direction == "in" && !ev.IsPaidEvent && autoEnabled && autoReply && s.ConnMgr != nil && ctx.Err() == nil {
		s.ensureAICSSchema(ctx)
		var messageDBID int64
		_ = s.Store.DB.QueryRowContext(ctx, `SELECT id FROM messages WHERE account_id = ? AND external_id = ? LIMIT 1`, accountDBID, extID).Scan(&messageDBID)
		req := xianyu.IncomingAutoReplyRequest{
			AccountDBID:    accountDBID,
			MessageDBID:    messageDBID,
			MyUID:          myUID,
			SellerNickname: nickname,
			ConversationID: ev.ConversationID,
			PeerID:         peerID,
			BuyerNick:      ev.BuyerName,
			ItemID:         ev.ItemID,
			Direction:      direction,
			MsgType:        msgType,
			Content:        ev.Content,
			Payload:        ev.Payload,
			IsPaidEvent:    ev.IsPaidEvent,
			FallbackAI:     s.fallbackAIConfig(),
			SendTextFn: func(sendCtx context.Context, accID int64, convID, receiverID, text string) (string, error) {
				id, sendErr := s.ConnMgr.SendTextWithID(sendCtx, accID, convID, receiverID, text)
				if sendErr != nil {
					log.Printf("[ws] auto-reply send failed account=%d conv=%s: %v", accID, convID, sendErr)
				}
				return id, sendErr
			},
			NotifyFn: func(notifyCtx context.Context, event, title, markdown string) {
				if s.NotifySvc != nil {
					s.NotifySvc.Send(notifyCtx, event, title, markdown, true)
				}
			},
		}
		debounceSec := 0
		if raw, found, _ := s.Store.GetSetting(ctx, "ai_cs_debounce_sec", ""); found {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
				if n > 15 {
					n = 15
				}
				debounceSec = n
			}
		}
		if debounceSec > 0 && msgType == "text" {
			s.scheduleDebouncedAutoReply(req, time.Duration(debounceSec)*time.Second)
		} else {
			s.dispatchAutoReplyNow(req)
		}
	}
}

type pendingDebouncedReply struct {
	texts []string
	req   xianyu.IncomingAutoReplyRequest
	timer *time.Timer
}

func (s *Server) scheduleDebouncedAutoReply(req xianyu.IncomingAutoReplyRequest, wait time.Duration) {
	key := fmt.Sprintf("%d:%s", req.AccountDBID, strings.TrimSpace(req.ConversationID))
	s.replyDebounceMu.Lock()
	defer s.replyDebounceMu.Unlock()
	if s.replyDebounce == nil {
		s.replyDebounce = make(map[string]*pendingDebouncedReply)
	}
	if existing, ok := s.replyDebounce[key]; ok {
		existing.timer.Stop()
		existing.texts = append(existing.texts, req.Content)
		existing.req = req
		existing.req.Content = strings.Join(existing.texts, "\n")
		existing.timer = time.AfterFunc(wait, func() {
			s.fireDebouncedAutoReply(key)
		})
		return
	}
	entry := &pendingDebouncedReply{
		texts: []string{req.Content},
		req:   req,
	}
	entry.timer = time.AfterFunc(wait, func() {
		s.fireDebouncedAutoReply(key)
	})
	s.replyDebounce[key] = entry
}

func (s *Server) fireDebouncedAutoReply(key string) {
	s.replyDebounceMu.Lock()
	entry, ok := s.replyDebounce[key]
	if ok {
		delete(s.replyDebounce, key)
	}
	s.replyDebounceMu.Unlock()
	if !ok || entry == nil {
		return
	}
	s.dispatchAutoReplyNow(entry.req)
}

func (s *Server) dispatchAutoReplyNow(req xianyu.IncomingAutoReplyRequest) {
	replyCtx, replyCancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer replyCancel()
	outcome := xianyu.ProcessIncomingAutoReply(replyCtx, s.Store, req)
	if outcome.Replied {
		s.EmitEvent("chat.message", map[string]any{
			"account_id":      req.AccountDBID,
			"conversation_id": req.ConversationID,
			"direction":       "out",
			"msg_type":        "text",
			"content":         outcome.ReplyText,
			"sender_id":       req.MyUID,
			"auto":            true,
			"source":          outcome.Source,
		})
	}
}

func (s *Server) matchReplyRule(ctx context.Context, accountDBID int64, itemID, content string) string {
	return xianyu.MatchKeywordReplyRule(ctx, s.Store, accountDBID, itemID, content)
}
