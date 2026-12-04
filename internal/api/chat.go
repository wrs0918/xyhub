package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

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

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, sender_id, content, direction, handled, created_at
		FROM messages
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	type msgDTO struct {
		ID             int64  `json:"id"`
		AccountID      int64  `json:"account_id"`
		ConversationID string `json:"conversation_id"`
		SenderID       string `json:"sender_id"`
		Content        string `json:"content"`
		Direction      string `json:"direction"`
		Handled        bool   `json:"handled"`
		CreatedAt      string `json:"created_at"`
	}
	out := []msgDTO{}
	for rows.Next() {
		var m msgDTO
		if rows.Scan(&m.ID, &m.AccountID, &m.ConversationID, &m.SenderID, &m.Content, &m.Direction, &m.Handled, &m.CreatedAt) == nil {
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
	if err := s.ConnMgr.SendText(r.Context(), body.AccountID, body.ConversationID, body.ReceiverID, body.Content); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source)
		VALUES (?, '', ?, 'me', 'out', ?, 1, ?, 'text', 'manual')
	`, body.AccountID, body.ConversationID, body.Content, nowStr)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"dry_run": false,
		"message": "消息已发送",
	})
}

func (s *Server) lookupConversation(ctx context.Context, ref string) (map[string]any, int64, int64, string, string, error) {
	raw := strings.TrimSpace(ref)
	query := `
		SELECT id, account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar,
		       item_id, item_title, item_image, last_message, last_message_at, last_message_direction,
		       unread_count, message_count, order_no, history_complete, last_read_at
		FROM chat_conversations
	`
	var row *sql.Row
	if idNum, err := strconv.ParseInt(raw, 10, 64); err == nil {
		row = s.Store.DB.QueryRowContext(ctx, query+` WHERE id = ?`, idNum)
	} else {
		row = s.Store.DB.QueryRowContext(ctx, query+` WHERE conversation_id = ? ORDER BY id ASC LIMIT 1`, raw)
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
	)
	if err := row.Scan(
		&id, &accID, &convID, &role, &buyerID, &buyerNick, &buyerAvatar,
		&itemID, &itemTitle, &itemImage, &lastMsg, &lastMsgAt, &lastMsgDir,
		&unreadCnt, &msgCnt, &orderNo, &historyComplete, &lastReadAt,
	); err != nil {
		return nil, 0, 0, "", "", err
	}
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
	}
	return dto, id, accID, convID, buyerID, nil
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	if limit > 200 {
		limit = 200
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
	var total, unreadTotal int
	_ = s.Store.DB.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(unread_count), 0) FROM chat_conversations WHERE "+where, args...).Scan(&total, &unreadTotal)

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar,
		       item_id, item_title, item_image, last_message, last_message_at, last_message_direction,
		       unread_count, message_count, order_no, history_complete, last_read_at
		FROM chat_conversations
		WHERE `+where+`
		ORDER BY last_message_at IS NULL, last_message_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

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
		)
		if rows.Scan(
			&id, &aID, &cID, &rRole, &buyerID, &buyerNick, &buyerAvatar,
			&itemID, &itemTitle, &itemImage, &lastMsg, &lastMsgAt, &lastMsgDir,
			&unreadCnt, &msgCnt, &orderNo, &historyComplete, &lastReadAt,
		) != nil {
			continue
		}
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
	_ = s.Store.DB.QueryRowContext(ctx, `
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

func (s *Server) handleListConversationMessages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	convDTO, convDBID, accID, convID, _, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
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

	conds := []string{"account_id = ?", "conversation_id = ?"}
	args := []any{accID, convID}
	if beforeID != nil {
		conds = append(conds, "id < ?")
		args = append(args, *beforeID)
	}
	args = append(args, limit+1)

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, account_id, conversation_id, sender_id, sender_nick, direction, content, msg_type, created_at
		FROM messages
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	items := []map[string]any{}
	for rows.Next() {
		var (
			id, aID                   int64
			cID, senderID, senderNick string
			dir, content, msgType     string
			createdAt                 string
		)
		if rows.Scan(&id, &aID, &cID, &senderID, &senderNick, &dir, &content, &msgType, &createdAt) == nil {
			items = append(items, map[string]any{
				"id":              id,
				"account_id":      aID,
				"conversation_id": cID,
				"conversation_pk": convDBID,
				"sender_id":       senderID,
				"sender_nick":     senderNick,
				"direction":       dir,
				"content":         content,
				"msg_type":        msgType,
				"created_at":      createdAt,
			})
		}
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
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

func (s *Server) handleMarkConversationRead(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, convDBID, _, _, _, err := s.lookupConversation(ctx, chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE chat_conversations SET unread_count = 0, last_read_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, convDBID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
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
	if err := s.ConnMgr.SendText(ctx, accID, convID, buyerID, body.Content); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = s.Store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source)
		VALUES (?, '', ?, 'me', 'out', ?, 1, ?, 'text', 'manual')
	`, accID, convID, body.Content, nowStr)
	_, _ = s.Store.DB.ExecContext(ctx, `
		UPDATE chat_conversations SET last_message = ?, last_message_at = ?, last_message_direction = 'out', unread_count = 0, updated_at = ? WHERE id = ?
	`, body.Content, nowStr, nowStr, convDBID)

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "回复已发送"})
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
	rows, err := s.Store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	started := []int64{}
	alreadyRunning := []int64{}
	for rows.Next() {
		var dbID int64
		var accKey, cookie string
		if rows.Scan(&dbID, &accKey, &cookie) != nil {
			continue
		}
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
			INSERT INTO chat_sync_states (account_id, status, mode, phase, started_at, updated_at, created_at)
			VALUES (?, 'running', ?, 'sessions', ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET status = 'running', mode = excluded.mode, phase = 'sessions', error = '', started_at = excluded.started_at, updated_at = excluded.updated_at
		`, dbID, body.Mode, nowStr, nowStr, nowStr)

		go func(id int64, uid, ck, mode string, cctx context.Context, stop context.CancelFunc) {
			defer func() {
				stop()
				s.chatSyncMu.Lock()
				delete(s.chatSyncCancel, id)
				s.chatSyncMu.Unlock()
			}()
			myIDs := map[string]bool{uid: true}
			page := xianyu.FetchSessionsPage(cctx, ck, myIDs, 50, 0, "", &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, id),
			})
			imported := 0
			for _, sess := range page.Items {
				_ = xianyu.UpsertChatConversation(cctx, s.Store, id, sess)
				mPage := xianyu.FetchMessagesPage(cctx, ck, sess.ConversationID, myIDs, sess.Role, sess.PeerID, 30, 0, nil)
				for _, m := range mPage.Items {
					if ins, _ := xianyu.UpsertChatMessage(cctx, s.Store, id, m, mode); ins {
						imported++
					}
				}
			}
			finStr := db.FormatUTCTime(db.NowUTC())
			_, _ = s.Store.DB.ExecContext(context.Background(), `
				UPDATE chat_sync_states
				SET status = 'done', phase = 'done', conversations_total = ?, conversations_done = ?,
				    messages_imported = ?, finished_at = ?, last_success_at = ?, updated_at = ?
				WHERE account_id = ?
			`, len(page.Items), len(page.Items), imported, finStr, finStr, finStr, id)
		}(dbID, accKey, cookie, body.Mode, syncCtx, cancel)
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
	rows, err := s.Store.DB.QueryContext(ctx, `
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
