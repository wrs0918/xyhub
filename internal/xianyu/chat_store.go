package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"strings"
	"time"
)

// UpsertChatConversation persists a NormalizedSession to chat_conversations,
// enriches missing metadata from local DB, refreshes message_count, and backfills orders.conversation_id.
func UpsertChatConversation(ctx context.Context, store *db.Store, accountDBID int64, s NormalizedSession) error {
	if store == nil || store.DB == nil || s.ConversationID == "" {
		return nil
	}
	s.ConversationID = stripGoofishDomain(s.ConversationID)
	s.PeerID = stripGoofishDomain(s.PeerID)

	rdb := store.Reader()

	// 1. Resolve empty Role via platform_items / orders, defaulting to "seller".
	if s.Role == "" {
		var existingRole string
		if qErr := rdb.QueryRowContext(ctx, `SELECT role FROM chat_conversations WHERE account_id = ? AND conversation_id = ?`, accountDBID, s.ConversationID).Scan(&existingRole); qErr == nil && existingRole != "" {
			s.Role = existingRole
		} else if s.ItemID != "" {
			var found int
			if err := rdb.QueryRowContext(ctx, `SELECT 1 FROM platform_items WHERE account_id = ? AND item_id = ? LIMIT 1`, accountDBID, s.ItemID).Scan(&found); err == nil {
				s.Role = "seller"
			}
		}
		if s.Role == "" && s.OrderNo != "" {
			var found int
			if err := rdb.QueryRowContext(ctx, `SELECT 1 FROM orders WHERE account_id = ? AND order_no = ? LIMIT 1`, accountDBID, s.OrderNo).Scan(&found); err == nil {
				s.Role = "seller"
			}
		}
		if s.Role == "" {
			s.Role = "seller"
		}
	}

	// 2. Enrich empty ItemTitle / ItemImage from platform_items or orders.
	if (s.ItemTitle == "" || s.ItemImage == "") && s.ItemID != "" {
		var piTitle, piImgs string
		if err := rdb.QueryRowContext(ctx, `SELECT title, image_urls_json FROM platform_items WHERE account_id = ? AND item_id = ? LIMIT 1`, accountDBID, s.ItemID).Scan(&piTitle, &piImgs); err == nil {
			if s.ItemTitle == "" && piTitle != "" {
				s.ItemTitle = piTitle
			}
			if s.ItemImage == "" && piImgs != "" {
				var urls []string
				if json.Unmarshal([]byte(piImgs), &urls) == nil && len(urls) > 0 {
					s.ItemImage = urls[0]
				}
			}
		}
	}
	if (s.ItemTitle == "" || s.ItemImage == "" || s.PeerNick == "") && (s.OrderNo != "" || s.PeerID != "") {
		var oTitle, oImage, oNick, oOrderNo string
		var qErr error
		if s.OrderNo != "" {
			qErr = rdb.QueryRowContext(ctx, `SELECT item_title, item_image, buyer_nick, order_no FROM orders WHERE account_id = ? AND order_no = ? LIMIT 1`, accountDBID, s.OrderNo).Scan(&oTitle, &oImage, &oNick, &oOrderNo)
		} else {
			qErr = rdb.QueryRowContext(ctx, `SELECT item_title, item_image, buyer_nick, order_no FROM orders WHERE account_id = ? AND buyer_id = ? ORDER BY id DESC LIMIT 1`, accountDBID, s.PeerID).Scan(&oTitle, &oImage, &oNick, &oOrderNo)
		}
		if qErr == nil {
			if s.ItemTitle == "" && oTitle != "" {
				s.ItemTitle = oTitle
			}
			if s.ItemImage == "" && oImage != "" {
				s.ItemImage = oImage
			}
			if s.PeerNick == "" && oNick != "" {
				s.PeerNick = oNick
			}
			if s.OrderNo == "" && oOrderNo != "" {
				s.OrderNo = oOrderNo
			}
		}
	}

	if IsOfficialSystemPeerID(s.PeerID, "") {
		s.Unread = 0
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	lastAt := db.FormatUTCTimePtr(s.LastMessageAt)
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations
		(account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar, item_id, item_title, item_image,
		 last_message, last_message_at, last_message_direction, order_no, unread_count, message_count, platform_version, sort_index, history_complete, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 0, ?, ?)
		ON CONFLICT(account_id, conversation_id) DO UPDATE SET
			role = CASE WHEN excluded.role != '' THEN excluded.role ELSE chat_conversations.role END,
			buyer_id = CASE WHEN excluded.buyer_id != '' THEN excluded.buyer_id ELSE chat_conversations.buyer_id END,
			buyer_nick = CASE WHEN excluded.buyer_nick != '' THEN excluded.buyer_nick ELSE chat_conversations.buyer_nick END,
			buyer_avatar = CASE WHEN excluded.buyer_avatar != '' THEN excluded.buyer_avatar ELSE chat_conversations.buyer_avatar END,
			item_id = CASE WHEN excluded.item_id != '' THEN excluded.item_id ELSE chat_conversations.item_id END,
			item_title = CASE WHEN excluded.item_title != '' THEN excluded.item_title ELSE chat_conversations.item_title END,
			item_image = CASE WHEN excluded.item_image != '' THEN excluded.item_image ELSE chat_conversations.item_image END,
			last_message = CASE WHEN excluded.last_message != '' THEN excluded.last_message ELSE chat_conversations.last_message END,
			last_message_at = COALESCE(excluded.last_message_at, chat_conversations.last_message_at),
			last_message_direction = CASE WHEN excluded.last_message_direction != '' THEN excluded.last_message_direction ELSE chat_conversations.last_message_direction END,
			order_no = CASE WHEN excluded.order_no != '' THEN excluded.order_no ELSE chat_conversations.order_no END,
			unread_count = excluded.unread_count,
			platform_version = MAX(chat_conversations.platform_version, excluded.platform_version),
			sort_index = MAX(chat_conversations.sort_index, excluded.sort_index),
			updated_at = excluded.updated_at
	`, accountDBID, s.ConversationID, s.Role, s.PeerID, s.PeerNick, s.PeerAvatar, s.ItemID, s.ItemTitle, s.ItemImage,
		s.LastMessage, lastAt, s.LastMessageDirection, s.OrderNo, s.Unread, s.Version, s.SortIndex, nowStr, nowStr)
	if err != nil {
		return err
	}

	// 3. Refresh message_count.
	_, _ = store.DB.ExecContext(ctx, `
		UPDATE chat_conversations
		SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?)
		WHERE account_id = ? AND conversation_id = ?
	`, accountDBID, s.ConversationID, accountDBID, s.ConversationID)

	// 4. Backfill orders.conversation_id where empty.
	BackfillOrderConversationID(ctx, store, accountDBID, s.ConversationID, s.OrderNo, s.PeerID)
	return nil
}

// BackfillOrderConversationID fills empty orders.conversation_id for matching (account_id, order_no) or (account_id, buyer_id).
func BackfillOrderConversationID(ctx context.Context, store *db.Store, accountDBID int64, conversationID, orderNo, buyerID string) {
	if store == nil || store.DB == nil {
		return
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	if strings.TrimSpace(orderNo) != "" {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE orders SET conversation_id = ?, updated_at = ?
			WHERE account_id = ? AND order_no = ? AND TRIM(COALESCE(conversation_id, '')) = ''
		`, cid, nowStr, accountDBID, strings.TrimSpace(orderNo))
	}
	if pid := stripGoofishDomain(buyerID); pid != "" {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE orders SET conversation_id = ?, updated_at = ?
			WHERE account_id = ? AND buyer_id = ? AND TRIM(COALESCE(conversation_id, '')) = ''
		`, cid, nowStr, accountDBID, pid)
	}
}

// IsSyntheticExternalID reports whether extID is a locally synthesized placeholder ID
// rather than a canonical Goofish/LWP server messageId.
func IsSyntheticExternalID(extID string) bool {
	return isSyntheticExternalID(extID)
}

func isSyntheticExternalID(extID string) bool {
	s := strings.TrimSpace(extID)
	for _, p := range []string{"manual-", "autoreply-", "live-", "lwp-", "fulfill-", "im-", "v-"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func isEchoSyntheticExternalID(extID string) bool {
	s := strings.TrimSpace(extID)
	for _, p := range []string{"manual-", "autoreply-", "live-", "lwp-", "fulfill-"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func isLiveOrLocalSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "live", "manual", "auto":
		return true
	}
	return false
}

func isEmptyPayloadVal(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []string:
		return len(x) == 0
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

func extractMediaURLFingerprint(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if u := normalizeMediaURL(mapStr(payload, "audio_url")); u != "" {
		return u
	}
	switch urls := payload["urls"].(type) {
	case []string:
		for _, raw := range urls {
			if u := normalizeMediaURL(raw); u != "" {
				return u
			}
		}
	case []any:
		for _, item := range urls {
			if s, ok := item.(string); ok {
				if u := normalizeMediaURL(s); u != "" {
					return u
				}
			}
		}
	}
	return ""
}

func hasConflictingMediaURLs(existingPayloadJSON string, incomingPayload map[string]any) bool {
	a := extractMediaURLFingerprint(parseJSONMap(existingPayloadJSON))
	b := extractMediaURLFingerprint(incomingPayload)
	return a != "" && b != "" && a != b
}

func mergeMessagePayloadJSON(existingPayload string, incoming map[string]any) string {
	merged := make(map[string]any)
	prevMap := parseJSONMap(existingPayload)
	if prevMap != nil {
		for k, v := range prevMap {
			if !isEmptyPayloadVal(v) {
				merged[k] = v
			}
		}
	}
	for k, v := range incoming {
		if !isEmptyPayloadVal(v) {
			merged[k] = v
		}
	}
	// Monotonic state flags: never revert true -> false on stale echoes or out-of-order syncs.
	if prevMap != nil {
		for _, monoKey := range []string{"peer_read", "recalled", "self_read"} {
			if asBool(prevMap[monoKey]) {
				merged[monoKey] = true
			}
		}
	}
	if len(merged) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(merged)
	if len(b) == 0 {
		return "{}"
	}
	return string(b)
}

func updateMatchedChatMessage(ctx context.Context, store *db.Store, accountDBID, existingID int64, existingExtID, existingType, existingDir, existingContent, existingPayload string, m NormalizedMessage) error {
	incomingPayload := m.Payload
	if strings.HasPrefix(existingExtID, "fulfill-") && m.ExternalID != "" && !isSyntheticExternalID(m.ExternalID) {
		cp := make(map[string]any, len(m.Payload)+1)
		for k, v := range m.Payload {
			cp[k] = v
		}
		cp["server_msg_id"] = m.ExternalID
		incomingPayload = cp
	}
	isRecallUpdate := m.Type == "withdraw" || asBool(incomingPayload["recalled"])
	if isRecallUpdate {
		cp := make(map[string]any, len(incomingPayload)+1)
		for k, v := range incomingPayload {
			cp[k] = v
		}
		cp["recalled"] = true
		incomingPayload = cp
	}

	mergedPayload := mergeMessagePayloadJSON(existingPayload, incomingPayload)

	newExtID := existingExtID
	if !strings.HasPrefix(existingExtID, "fulfill-") && m.ExternalID != "" && m.ExternalID != existingExtID && !isSyntheticExternalID(m.ExternalID) {
		var conflictID int64
		if err := store.Reader().QueryRowContext(ctx, `SELECT id FROM messages WHERE account_id = ? AND external_id = ?`, accountDBID, m.ExternalID).Scan(&conflictID); err != nil || conflictID == 0 || conflictID == existingID {
			newExtID = m.ExternalID
		}
	}

	existingWeakType := existingType == "" || existingType == "unknown" || existingType == "tip"
	upgradeToMedia := !isRecallUpdate && isMediaMsgType(m.Type) && (existingWeakType || isMediaPlaceholder(existingContent) || (m.Type == "audio" && existingType != "audio"))
	newType := existingType
	newDir := existingDir
	newContent := existingContent

	if isRecallUpdate {
		// Preserve already-captured original message content, type, and direction;
		// only enrich if the existing row was empty or a withdraw placeholder and origin_text is available.
		originText := strings.TrimSpace(mapStr(incomingPayload, "origin_text"))
		if (strings.TrimSpace(existingContent) == "" || strings.TrimSpace(existingContent) == "[撤回了一条消息]") && originText != "" {
			newContent = originText
			if existingType == "" || existingType == "unknown" || existingType == "withdraw" {
				newType = "text"
			}
			if rd := strings.TrimSpace(mapStr(incomingPayload, "recalled_direction")); (rd == "in" || rd == "out") && (existingDir == "" || existingDir == "system") {
				newDir = rd
			}
		}
	} else {
		if (existingWeakType && m.Type != "" && m.Type != "unknown") || upgradeToMedia {
			newType = m.Type
			if m.Direction != "" {
				newDir = m.Direction
			}
		}
		if m.Content != "" && (strings.TrimSpace(existingContent) == "" || existingWeakType) {
			newContent = m.Content
		}
	}

	newPayload := existingPayload
	trimmedOld := strings.TrimSpace(existingPayload)
	if mergedPayload != "{}" && (trimmedOld == "" || trimmedOld == "{}" || existingWeakType || upgradeToMedia || isRecallUpdate || mergedPayload != trimmedOld) {
		newPayload = mergedPayload
	}
	if strings.TrimSpace(newPayload) == "" {
		newPayload = "{}"
	}

	_, err := store.DB.ExecContext(ctx, `
		UPDATE messages
		SET external_id = ?,
		    msg_type = ?,
		    direction = ?,
		    content = ?,
		    payload_json = ?,
		    platform_version = CASE WHEN ? > platform_version THEN ? ELSE platform_version END
		WHERE id = ?
	`, newExtID, newType, newDir, newContent, newPayload, m.Version, m.Version, existingID)
	return err
}

// UpsertChatMessage persists a NormalizedMessage to messages (deduplicated by external_id,
// candidate_ids, and cross-source/echo content+timestamp window).
// Existing rows with msg_type IN ('unknown', 'tip') or empty payload_json are upgraded while
// preserving any cached transcript in payload_json.
func UpsertChatMessage(ctx context.Context, store *db.Store, accountDBID int64, m NormalizedMessage, source string) (inserted bool, err error) {
	if store == nil || store.DB == nil {
		return false, nil
	}
	m.ExternalID = strings.TrimSpace(m.ExternalID)
	if m.ExternalID == "" && len(m.CandidateIDs) > 0 {
		m.ExternalID = strings.TrimSpace(m.CandidateIDs[0])
	}
	if m.ExternalID == "" {
		return false, nil
	}
	incomingSource := firstNonEmpty(strings.TrimSpace(source), "sync")

	created := db.NowUTC()
	if m.CreatedAt != nil {
		created = m.CreatedAt.UTC()
	}

	type msgMatchRow struct {
		id          int64
		externalID  string
		msgType     string
		direction   string
		content     string
		payloadJSON string
		source      string
	}

	// 1. Check existing row by m.ExternalID OR any ID in m.CandidateIDs.
	lookupIDs := make([]string, 0, 1+len(m.CandidateIDs))
	seenID := make(map[string]bool, 1+len(m.CandidateIDs))
	addLookupID := func(raw string) {
		s := strings.TrimSpace(raw)
		if s != "" && !seenID[s] {
			seenID[s] = true
			lookupIDs = append(lookupIDs, s)
		}
	}
	addLookupID(m.ExternalID)
	for _, cid := range m.CandidateIDs {
		addLookupID(cid)
	}

	if len(lookupIDs) > 0 {
		placeholders := make([]string, len(lookupIDs))
		qArgs := make([]any, 0, 1+len(lookupIDs))
		qArgs = append(qArgs, accountDBID)
		for i, id := range lookupIDs {
			placeholders[i] = "?"
			qArgs = append(qArgs, id)
		}
		rows, qErr := store.DB.QueryContext(ctx, `
			SELECT id, external_id, COALESCE(msg_type, ''), COALESCE(direction, ''), COALESCE(content, ''), COALESCE(payload_json, ''), COALESCE(source, '')
			FROM messages
			WHERE account_id = ? AND external_id IN (`+strings.Join(placeholders, ",")+`)
			ORDER BY id ASC
		`, qArgs...)
		if qErr == nil {
			var matched *msgMatchRow
			for rows.Next() {
				var r msgMatchRow
				if rows.Scan(&r.id, &r.externalID, &r.msgType, &r.direction, &r.content, &r.payloadJSON, &r.source) == nil {
					if matched == nil || r.externalID == m.ExternalID {
						cp := r
						matched = &cp
						if r.externalID == m.ExternalID {
							break
						}
					}
				}
			}
			_ = rows.Close()
			if matched != nil && matched.id > 0 {
				if uErr := updateMatchedChatMessage(ctx, store, accountDBID, matched.id, matched.externalID, matched.msgType, matched.direction, matched.content, matched.payloadJSON, m); uErr != nil {
					return false, uErr
				}
				return false, nil
			}
		}
	}

	// 2. Cross-source / echo deduplication within ±10 seconds.
	if strings.TrimSpace(m.SessionID) != "" && strings.TrimSpace(m.Content) != "" {
		winStart := db.FormatUTCTime(created.Add(-10 * time.Second))
		winEnd := db.FormatUTCTime(created.Add(10 * time.Second))
		rows, qErr := store.DB.QueryContext(ctx, `
			SELECT id, external_id, COALESCE(msg_type, ''), COALESCE(direction, ''), COALESCE(content, ''), COALESCE(payload_json, ''), COALESCE(source, '')
			FROM messages
			WHERE account_id = ? AND conversation_id = ? AND direction = ? AND content = ?
			  AND created_at BETWEEN ? AND ?
			ORDER BY id ASC
		`, accountDBID, m.SessionID, m.Direction, m.Content, winStart, winEnd)
		if qErr == nil {
			var candidates []msgMatchRow
			for rows.Next() {
				var r msgMatchRow
				if rows.Scan(&r.id, &r.externalID, &r.msgType, &r.direction, &r.content, &r.payloadJSON, &r.source) == nil {
					candidates = append(candidates, r)
				}
			}
			_ = rows.Close()

			incomingIsLiveOrLocal := isLiveOrLocalSource(incomingSource)
			for _, cand := range candidates {
				if hasConflictingMediaURLs(cand.payloadJSON, m.Payload) {
					continue
				}
				existingIsLiveOrLocal := isLiveOrLocalSource(cand.source)
				if existingIsLiveOrLocal != incomingIsLiveOrLocal || isEchoSyntheticExternalID(cand.externalID) {
					if uErr := updateMatchedChatMessage(ctx, store, accountDBID, cand.id, cand.externalID, cand.msgType, cand.direction, cand.content, cand.payloadJSON, m); uErr != nil {
						return false, uErr
					}
					return false, nil
				}
			}
		}
	}

	// 2b. Recalled message fallback: if a local row still had a synthetic ID (e.g. manual-/autoreply-)
	// before recall synced, match by (conversation_id, recalled_direction, ±10s window) and mark recalled
	// instead of inserting a duplicate "[撤回了一条消息]" row.
	isRecallMsg := m.Type == "withdraw" || asBool(m.Payload["recalled"])
	if isRecallMsg && strings.TrimSpace(m.SessionID) != "" {
		winStart := db.FormatUTCTime(created.Add(-10 * time.Second))
		winEnd := db.FormatUTCTime(created.Add(10 * time.Second))
		recalledDir := strings.TrimSpace(mapStr(m.Payload, "recalled_direction"))
		originText := strings.TrimSpace(mapStr(m.Payload, "origin_text"))
		rows, qErr := store.Reader().QueryContext(ctx, `
			SELECT id, external_id, COALESCE(msg_type, ''), COALESCE(direction, ''), COALESCE(content, ''), COALESCE(payload_json, ''), COALESCE(source, '')
			FROM messages
			WHERE account_id = ? AND conversation_id = ? AND direction IN ('in', 'out')
			  AND created_at BETWEEN ? AND ?
			ORDER BY id ASC
		`, accountDBID, m.SessionID, winStart, winEnd)
		if qErr == nil {
			var candidates []msgMatchRow
			for rows.Next() {
				var r msgMatchRow
				if rows.Scan(&r.id, &r.externalID, &r.msgType, &r.direction, &r.content, &r.payloadJSON, &r.source) == nil {
					candidates = append(candidates, r)
				}
			}
			_ = rows.Close()
			for _, cand := range candidates {
				if recalledDir != "" && cand.direction != recalledDir {
					continue
				}
				if (originText != "" && strings.TrimSpace(cand.content) == originText) || isEchoSyntheticExternalID(cand.externalID) {
					if uErr := updateMatchedChatMessage(ctx, store, accountDBID, cand.id, cand.externalID, cand.msgType, cand.direction, cand.content, cand.payloadJSON, m); uErr != nil {
						return false, uErr
					}
					return false, nil
				}
			}
		}
	}

	// 3. Insert new message row.
	payloadStr := mergeMessagePayloadJSON("", m.Payload)
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO messages
		(account_id, external_id, conversation_id, sender_id, buyer_name, item_id, direction, content,
		 handled, created_at, msg_type, source, payload_json, sender_nick, platform_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, external_id) DO UPDATE SET
			direction = CASE WHEN excluded.msg_type = 'withdraw' AND messages.direction IN ('in', 'out') THEN messages.direction ELSE excluded.direction END,
			msg_type = CASE WHEN excluded.msg_type = 'withdraw' AND messages.msg_type NOT IN ('', 'unknown', 'tip', 'withdraw') THEN messages.msg_type ELSE excluded.msg_type END,
			content = CASE WHEN excluded.msg_type = 'withdraw' AND TRIM(COALESCE(messages.content, '')) NOT IN ('', '[撤回了一条消息]') THEN messages.content WHEN excluded.content != '' THEN excluded.content ELSE messages.content END,
			payload_json = CASE WHEN TRIM(COALESCE(excluded.payload_json, '')) NOT IN ('', '{}') THEN excluded.payload_json ELSE messages.payload_json END
		WHERE messages.msg_type IN ('unknown', 'tip') OR TRIM(COALESCE(messages.payload_json, '')) IN ('', '{}') OR excluded.msg_type = 'withdraw'
	`, accountDBID, m.ExternalID, m.SessionID, m.SenderID, m.SenderNick, m.ItemID, m.Direction, m.Content,
		db.FormatUTCTime(created), m.Type, incomingSource, payloadStr, m.SenderNick, m.Version)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 && m.Direction == "out" {
		MaybePauseConversationOnManualOut(ctx, store, accountDBID, m, incomingSource, created)
	}
	return affected > 0, nil
}

// DeduplicateChatMessages removes redundant cross-source / echo duplicate rows from messages
// for a single account and refreshes affected chat_conversations.message_count values.
func DeduplicateChatMessages(ctx context.Context, store *db.Store, accountDBID int64) int {
	if store == nil || store.DB == nil || accountDBID <= 0 {
		return 0
	}
	rows, err := store.DB.QueryContext(ctx, `
		SELECT id, conversation_id, external_id, COALESCE(direction, ''), COALESCE(content, ''),
		       COALESCE(msg_type, ''), COALESCE(payload_json, ''), COALESCE(source, ''), COALESCE(created_at, '')
		FROM messages
		WHERE account_id = ?
		ORDER BY conversation_id ASC, created_at ASC, id ASC
	`, accountDBID)
	if err != nil {
		return 0
	}
	type msgScan struct {
		id             int64
		conversationID string
		externalID     string
		direction      string
		content        string
		msgType        string
		payloadJSON    string
		source         string
		createdAt      time.Time
		hasTime        bool
		deleted        bool
	}
	var all []msgScan
	for rows.Next() {
		var r msgScan
		var createdStr string
		if rows.Scan(&r.id, &r.conversationID, &r.externalID, &r.direction, &r.content, &r.msgType, &r.payloadJSON, &r.source, &createdStr) == nil {
			if t, pErr := db.ParseUTCTime(createdStr); pErr == nil {
				r.createdAt = t
				r.hasTime = true
			}
			all = append(all, r)
		}
	}
	_ = rows.Close()

	scoreRow := func(r msgScan) int {
		score := 0
		if strings.HasPrefix(r.externalID, "fulfill-") {
			score += 1000
		}
		if !isSyntheticExternalID(r.externalID) {
			score += 100
		}
		trimmed := strings.TrimSpace(r.payloadJSON)
		if trimmed != "" && trimmed != "{}" {
			score += 20
			if strings.Contains(trimmed, `"transcript"`) {
				score += 10
			}
		}
		if r.msgType != "" && r.msgType != "unknown" && r.msgType != "tip" {
			score += 5
		}
		return score
	}

	var toDelete []int64
	affectedConvs := make(map[string]bool)
	transcriptPatch := make(map[int64]string)

	for i := 0; i < len(all); i++ {
		if all[i].deleted || !all[i].hasTime || strings.TrimSpace(all[i].conversationID) == "" || strings.TrimSpace(all[i].content) == "" {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if all[j].conversationID != all[i].conversationID {
				break
			}
			if all[j].deleted || !all[j].hasTime {
				continue
			}
			diff := all[i].createdAt.Sub(all[j].createdAt)
			if diff < 0 {
				diff = -diff
			}
			if diff > 10*time.Second {
				break
			}
			if all[j].direction != all[i].direction || all[j].content != all[i].content {
				continue
			}
			// Never collapse two distinct media messages (e.g. consecutive voice notes or images) with different URLs.
			if urlA, urlB := extractMediaURLFingerprint(parseJSONMap(all[j].payloadJSON)), extractMediaURLFingerprint(parseJSONMap(all[i].payloadJSON)); urlA != "" && urlB != "" && urlA != urlB {
				continue
			}

			aLive := isLiveOrLocalSource(all[j].source)
			bLive := isLiveOrLocalSource(all[i].source)
			isSysDup := all[i].direction == "system" && all[i].content == "[系统消息]" && diff <= 2*time.Second
			aSyn := isEchoSyntheticExternalID(all[j].externalID) && !strings.HasPrefix(all[j].externalID, "fulfill-")
			bSyn := isEchoSyntheticExternalID(all[i].externalID) && !strings.HasPrefix(all[i].externalID, "fulfill-")
			isDup := (aLive != bLive) || aSyn || bSyn || isSysDup
			if !isDup {
				continue
			}

			keepIdx, dropIdx := j, i
			sKeep, sDrop := scoreRow(all[j]), scoreRow(all[i])
			if sDrop > sKeep || (sDrop == sKeep && len(strings.TrimSpace(all[i].payloadJSON)) > len(strings.TrimSpace(all[j].payloadJSON))) {
				keepIdx, dropIdx = i, j
			}

			// Preserve cached transcript, recall, peer_read, and server_msg_id from dropped row if kept row lacks them.
			if dropMap := parseJSONMap(all[dropIdx].payloadJSON); dropMap != nil {
				keepMap := parseJSONMap(all[keepIdx].payloadJSON)
				if keepMap == nil {
					keepMap = make(map[string]any)
				}
				changed := false
				if tr := strings.TrimSpace(asString(dropMap["transcript"])); tr != "" && strings.TrimSpace(asString(keepMap["transcript"])) == "" {
					keepMap["transcript"] = tr
					changed = true
				}
				if srvID := strings.TrimSpace(asString(dropMap["server_msg_id"])); srvID != "" && strings.TrimSpace(asString(keepMap["server_msg_id"])) == "" {
					keepMap["server_msg_id"] = srvID
					changed = true
				}
				for _, monoKey := range []string{"recalled", "peer_read", "self_read"} {
					if asBool(dropMap[monoKey]) && !asBool(keepMap[monoKey]) {
						keepMap[monoKey] = true
						changed = true
					}
				}
				if changed {
					if b, mErr := json.Marshal(keepMap); mErr == nil && len(b) > 0 {
						all[keepIdx].payloadJSON = string(b)
						transcriptPatch[all[keepIdx].id] = string(b)
					}
				}
			}

			all[dropIdx].deleted = true
			toDelete = append(toDelete, all[dropIdx].id)
			affectedConvs[all[dropIdx].conversationID] = true
			if dropIdx == i {
				break
			}
		}
	}

	// Collapse any redundant system withdraw row ("[撤回了一条消息]") when an adjacent real message
	// within ±5s in the same conversation matches its recalled_direction / origin_text / already-recalled state.
	for i := 0; i < len(all); i++ {
		if all[i].deleted || !all[i].hasTime || (all[i].msgType != "withdraw" && all[i].content != "[撤回了一条消息]") {
			continue
		}
		wdMap := parseJSONMap(all[i].payloadJSON)
		wdDir := strings.TrimSpace(mapStr(wdMap, "recalled_direction"))
		wdOrigin := strings.TrimSpace(mapStr(wdMap, "origin_text"))
		for j := 0; j < len(all); j++ {
			if j == i || all[j].deleted || !all[j].hasTime || all[j].conversationID != all[i].conversationID {
				continue
			}
			if all[j].direction != "in" && all[j].direction != "out" {
				continue
			}
			diff := all[i].createdAt.Sub(all[j].createdAt)
			if diff < 0 {
				diff = -diff
			}
			if diff > 5*time.Second {
				continue
			}
			if wdDir != "" && all[j].direction != wdDir {
				continue
			}
			targetMap := parseJSONMap(all[j].payloadJSON)
			matched := asBool(targetMap["recalled"]) ||
				(wdOrigin != "" && strings.TrimSpace(all[j].content) == wdOrigin) ||
				isEchoSyntheticExternalID(all[j].externalID)
			if !matched {
				continue
			}
			if targetMap == nil {
				targetMap = make(map[string]any)
			}
			if !asBool(targetMap["recalled"]) {
				targetMap["recalled"] = true
				if b, mErr := json.Marshal(targetMap); mErr == nil && len(b) > 0 {
					all[j].payloadJSON = string(b)
					transcriptPatch[all[j].id] = string(b)
				}
			}
			all[i].deleted = true
			toDelete = append(toDelete, all[i].id)
			affectedConvs[all[i].conversationID] = true
			break
		}
	}

	if len(toDelete) == 0 {
		return 0
	}

	for keepID, payloadStr := range transcriptPatch {
		_, _ = store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, payloadStr, keepID)
	}
	for _, delID := range toDelete {
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM messages WHERE id = ?`, delID)
	}
	for cid := range affectedConvs {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE chat_conversations
			SET message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?)
			WHERE account_id = ? AND conversation_id = ?
		`, accountDBID, cid, accountDBID, cid)
	}
	return len(toDelete)
}

// DeduplicateAllChatMessages runs DeduplicateChatMessages across all accounts present in messages.
func DeduplicateAllChatMessages(ctx context.Context, store *db.Store) int {
	if store == nil || store.DB == nil {
		return 0
	}
	rows, err := store.DB.QueryContext(ctx, `SELECT DISTINCT account_id FROM messages`)
	if err != nil {
		return 0
	}
	var accIDs []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && id > 0 {
			accIDs = append(accIDs, id)
		}
	}
	_ = rows.Close()

	total := 0
	for _, accID := range accIDs {
		total += DeduplicateChatMessages(ctx, store, accID)
	}
	return total
}

// RepairPollutedChatData cleans invalid/ghost conversations, polluted nicknames,
// and performs a one-time per-account avatar reset so previously inverted isOwner avatars re-fetch cleanly.
func RepairPollutedChatData(ctx context.Context, store *db.Store, accountDBID int64, myUID, myNick string) {
	if store == nil || store.DB == nil || accountDBID <= 0 {
		return
	}
	myUID = stripGoofishDomain(myUID)
	myNick = strings.TrimSpace(myNick)

	if myUID != "" {
		_, _ = store.DB.ExecContext(ctx, `
			DELETE FROM chat_conversations
			WHERE account_id = ?
			  AND (TRIM(COALESCE(buyer_id, '')) IN ('', '0', '-1') OR buyer_id LIKE '-%' OR buyer_id = ?)
		`, accountDBID, myUID)
	} else {
		_, _ = store.DB.ExecContext(ctx, `
			DELETE FROM chat_conversations
			WHERE account_id = ?
			  AND (TRIM(COALESCE(buyer_id, '')) IN ('', '0', '-1') OR buyer_id LIKE '-%')
		`, accountDBID)
	}

	if myNick != "" {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE chat_conversations
			SET buyer_nick = ''
			WHERE account_id = ?
			  AND (buyer_nick = ? OR buyer_nick LIKE '%你有一条新消息%' OR buyer_nick LIKE '%交易成功%' OR buyer_nick LIKE '%自动捐出%')
		`, accountDBID, myNick)
	} else {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE chat_conversations
			SET buyer_nick = ''
			WHERE account_id = ?
			  AND (buyer_nick LIKE '%你有一条新消息%' OR buyer_nick LIKE '%交易成功%' OR buyer_nick LIKE '%自动捐出%')
		`, accountDBID)
	}

	fixKey := fmt.Sprintf("chat_avatar_fix_v213_%d", accountDBID)
	if val, found, _ := store.GetSetting(ctx, fixKey, ""); !found || val != "1" {
		_, _ = store.DB.ExecContext(ctx, `UPDATE chat_conversations SET buyer_avatar = '' WHERE account_id = ?`, accountDBID)
		_ = store.SetSetting(ctx, fixKey, "1")
	}

	// Auto-repair any existing voice message rows whose payload already contains audio_url
	// but whose msg_type or direction was previously misclassified as text/tip/system.
	if myUID != "" {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE messages
			SET msg_type = 'audio',
			    direction = CASE WHEN direction = 'system' THEN (CASE WHEN sender_id = ? THEN 'out' ELSE 'in' END) ELSE direction END
			WHERE account_id = ?
			  AND payload_json LIKE '%"audio_url"%'
			  AND (msg_type != 'audio' OR direction = 'system')
		`, myUID, accountDBID)
	} else {
		_, _ = store.DB.ExecContext(ctx, `
			UPDATE messages
			SET msg_type = 'audio',
			    direction = CASE WHEN direction = 'system' THEN 'in' ELSE direction END
			WHERE account_id = ?
			  AND payload_json LIKE '%"audio_url"%'
			  AND (msg_type != 'audio' OR direction = 'system')
		`, accountDBID)
	}

	DeduplicateChatMessages(ctx, store, accountDBID)
}

// BackfillConversationLastMessage fills empty chat_conversations.last_message / last_message_at / last_message_direction
// from the latest persisted row in messages for (accountDBID, conversationID).
func BackfillConversationLastMessage(ctx context.Context, store *db.Store, accountDBID int64, conversationID string) {
	if store == nil || store.DB == nil {
		return
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return
	}
	var content, dir, createdAt string
	err := store.DB.QueryRowContext(ctx, `
		SELECT content, direction, created_at
		FROM messages
		WHERE account_id = ? AND conversation_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, accountDBID, cid).Scan(&content, &dir, &createdAt)
	if err != nil || strings.TrimSpace(content) == "" {
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = store.DB.ExecContext(ctx, `
		UPDATE chat_conversations
		SET last_message = CASE WHEN TRIM(COALESCE(last_message, '')) = '' THEN ? ELSE last_message END,
		    last_message_at = COALESCE(last_message_at, ?),
		    last_message_direction = CASE WHEN TRIM(COALESCE(last_message_direction, '')) = '' THEN ? ELSE last_message_direction END,
		    message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
		    updated_at = ?
		WHERE account_id = ? AND conversation_id = ?
	`, content, createdAt, dir, accountDBID, cid, nowStr, accountDBID, cid)
}
