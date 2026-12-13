package xianyu

import (
	"context"
	"encoding/base64"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"strings"
	"time"
)

// ExtractChatEvent parses a live LWP WebSocket frame (plain dict, Base64 JSON, or Base64+MsgPack)
// into a normalized LiveChatEvent (including paid-order event detection).
func ExtractChatEvent(rawFrame any) *LiveChatEvent {
	frame := normalizeRawFrame(rawFrame)
	if frame == nil {
		return nil
	}
	var packages []any
	if body := asMap(frame["body"]); body != nil {
		packages = asSlice(asMap(body["syncPushPackage"])["data"])
	} else if spp := asMap(frame["syncPushPackage"]); spp != nil {
		packages = asSlice(spp["data"])
	} else if frame["1"] != nil || frame["10"] != nil {
		packages = []any{frame}
	} else {
		return nil
	}

	for _, rawPkg := range packages {
		if pm := asMap(rawPkg); pm != nil {
			if ot := asInt(pm["objectType"]); ot != 0 && ot != 40000 {
				continue
			}
		}
		pkg := decodePackageEntry(rawPkg)
		if pkg == nil {
			continue
		}
		message := asMap(pkg["1"])
		if message == nil {
			continue
		}
		meta := asMap(message["10"])
		extJSON := parseJSONMap(meta["extJson"])
		bizTag := parseJSONMap(meta["bizTag"])
		if mapStr(extJSON, "msgArg1") == "MsgTips" {
			continue
		}

		reminderContent := mapStr(meta, "reminderContent")
		text := reminderContent
		senderID := stripGoofishDomain(firstNonEmpty(mapStr(meta, "senderUserId"), mapStr(meta, "fromId")))
		buyerName := firstNonEmpty(mapStr(meta, "reminderTitle"), mapStr(meta, "senderNick"), mapStr(meta, "buyerNick"), mapStr(meta, "nick"))
		cid := stripGoofishDomain(firstNonEmpty(asString(message["2"]), mapStr(meta, "cid")))

		var receivers []string
		seenRec := make(map[string]bool)
		addReceiver := func(raw any) {
			switch x := raw.(type) {
			case []any:
				for _, item := range x {
					if r := stripGoofishDomain(asString(item)); r != "" && !seenRec[r] {
						seenRec[r] = true
						receivers = append(receivers, r)
					}
				}
			case []string:
				for _, item := range x {
					if r := stripGoofishDomain(item); r != "" && !seenRec[r] {
						seenRec[r] = true
						receivers = append(receivers, r)
					}
				}
			case string:
				for _, part := range strings.Split(x, ",") {
					if r := stripGoofishDomain(part); r != "" && !seenRec[r] {
						seenRec[r] = true
						receivers = append(receivers, r)
					}
				}
			}
		}
		addReceiver(message["11"])
		addReceiver(meta["receivers"])

		candidateIDs := collectCandidateIDs(
			message["3"],
			bizTag["messageId"],
			extJSON["messageId"],
			meta["messageId"],
		)
		externalID := ""
		if len(candidateIDs) > 0 {
			externalID = candidateIDs[0]
		}
		tsMS := asInt64(firstNonNil(message["5"], meta["createAt"], meta["timeStamp"]))
		if externalID == "" && message["5"] != nil && cid != "" && senderID != "" {
			externalID = fmt.Sprintf("lwp-%s-%s-%s", cid, senderID, asString(message["5"]))
		}

		itemDict := asMap(meta["item"])
		urlItemID, urlOrderID := extractQueryIDs(mapStr(meta, "reminderUrl"))
		itemID := firstNonEmpty(
			mapStr(itemDict, "itemId"),
			mapStr(meta, "itemId"),
			mapStr(bizTag, "itemId"),
			mapStr(extJSON, "itemId"),
			urlItemID,
		)
		orderID := firstNonEmpty(
			mapStr(meta, "bizOrderId"), mapStr(meta, "orderId"), mapStr(meta, "tid"),
			mapStr(bizTag, "bizOrderId"), mapStr(bizTag, "orderId"), mapStr(bizTag, "tid"),
			mapStr(extJSON, "bizOrderId"), mapStr(extJSON, "orderId"), mapStr(extJSON, "tid"),
			urlOrderID,
		)

		var amountCNY *float64
		for _, cand := range []any{meta["amount"], itemDict["price"], bizTag["amount"]} {
			if amt, ok := parseEventAmount(cand, false); ok {
				amountCNY = &amt
				break
			}
		}

		msgType := "text"
		payload := make(map[string]any)
		if pkgStatus := asInt(firstNonNil(pkg["4"], pkg["msgStatus"])); pkgStatus == 2 {
			msgType = "withdraw"
			payload["recalled"] = true
			if text == "" {
				text = "[撤回了一条消息]"
			}
		}
		readSetting := asInt(firstNonNil(message["12"], message["msgReadStatusSetting"]))
		recvCnt := asInt(firstNonNil(message["7"], message["receiverCount"]))
		unreadRaw := firstNonNil(message["8"], message["unreadCount"])
		var unreadPtr *int
		hasReadStatus := false
		if readSetting != 2 {
			if unreadRaw != nil {
				u := asInt(unreadRaw)
				unreadPtr = &u
				hasReadStatus = true
			} else if readSetting == 1 || recvCnt > 0 {
				u := 0
				unreadPtr = &u
				hasReadStatus = true
			}
		}
		extraTexts := []string{mapStr(bizTag, "taskName"), mapStr(extJSON, "taskName")}
		contentObj := asMap(message["6"])
		outerCT := asInt(firstNonNil(contentObj["1"], contentObj["contentType"]))
		payload3 := asMap(contentObj["3"])
		var candidateBlobs []any
		for _, blobKey := range []string{"5", "1", "2"} {
			if rawBlob := payload3[blobKey]; rawBlob != nil {
				candidateBlobs = append(candidateBlobs, rawBlob)
			}
		}
		// Also inspect direct LWP MessageContent fields (e.g. contentType=3 audio or contentType=2 image
		// sent directly on message["6"] without wrapping inside 101 custom payload3).
		if contentObj != nil {
			for _, directKey := range []string{"audio", "voice", "audioContent", "image", "4", "5", "6", "2", "content"} {
				if rawVal := contentObj[directKey]; rawVal != nil {
					if m := asMap(rawVal); m != nil {
						if directKey == "audio" || directKey == "voice" || directKey == "audioContent" {
							candidateBlobs = append(candidateBlobs, map[string]any{"contentType": CTAudio, directKey: m})
						} else if directKey == "image" {
							candidateBlobs = append(candidateBlobs, map[string]any{"contentType": CTImage, "image": m})
						} else {
							candidateBlobs = append(candidateBlobs, m)
						}
					} else if outerCT == CTAudio || outerCT == CTImage {
						if dec := decodeContentBlob(rawVal); len(dec) > 0 {
							candidateBlobs = append(candidateBlobs, dec)
						}
					}
				}
			}
			if outerCT == CTAudio || hasAudioContent(contentObj) {
				candidateBlobs = append(candidateBlobs, contentObj)
			}
		}

		for _, rawBlob := range candidateBlobs {
			decoded := decodeContentBlob(rawBlob)
			if len(decoded) == 0 {
				continue
			}
			contentNode := asMap(decoded["content"])
			if contentNode == nil {
				contentNode = decoded
			}
			ct := asInt(contentNode["contentType"])
			if ct == 0 && contentNode["type"] != nil {
				ct = asInt(contentNode["type"])
			}
			if ct == 101 {
				if customData := asMap(contentNode["custom"])["data"]; customData != nil {
					inner := decodeContentBlob(customData)
					if len(inner) > 0 {
						if nested := asMap(inner["content"]); nested != nil {
							contentNode = nested
						} else {
							contentNode = inner
						}
						ct = asInt(contentNode["contentType"])
						if ct == 0 && contentNode["type"] != nil {
							ct = asInt(contentNode["type"])
						}
					}
				}
			}
			if ct == 0 && outerCT > 0 && outerCT != 101 {
				ct = outerCT
			}

			parsedType, parsedText, parsedOrder, parsedItem := parseNormalizedContent(contentNode, ct, payload)
			if parsedType != "" && parsedType != "unknown" {
				if parsedType == "audio" || msgType != "audio" {
					msgType = parsedType
				}
				if parsedType == "text" && parsedText != "" {
					text = parsedText
				} else if text == "" && parsedText != "" {
					text = parsedText
				}
			}
			if parsedOrder != "" && orderID == "" {
				orderID = parsedOrder
			}
			if parsedItem != "" && itemID == "" {
				itemID = parsedItem
			}

			walked := walkPayloadMetadata(decoded)
			if walked.orderID != "" && orderID == "" {
				orderID = walked.orderID
			}
			if walked.itemID != "" && itemID == "" {
				itemID = walked.itemID
			}
			if walked.amountCNY != nil && amountCNY == nil {
				amountCNY = walked.amountCNY
			}
			if len(walked.texts) > 0 {
				extraTexts = append(extraTexts, walked.texts...)
				if text == "" {
					text = walked.texts[0]
				}
			}
		}
		if msgType == "audio" && text == "" {
			text = "[语音]"
		}

		if amountCNY == nil {
			allTexts := append([]string{text, reminderContent}, extraTexts...)
			for _, ctStr := range allTexts {
				if m := amountRe.FindStringSubmatch(ctStr); len(m) >= 2 {
					if amt, ok := parseEventAmount(m[1], false); ok {
						amountCNY = &amt
						break
					}
				}
			}
		}

		isPaid := detectPaidEvent(append([]string{reminderContent, text}, extraTexts...)...)
		if text == "" && (orderID != "" || isPaid) {
			text = "[订单消息]"
			if msgType == "text" {
				msgType = "card"
			}
		}
		if text != "" && senderID != "" && cid != "" {
			var outPayload map[string]any
			if len(payload) > 0 {
				outPayload = payload
			}
			return &LiveChatEvent{
				ExternalID:     externalID,
				CandidateIDs:   candidateIDs,
				ConversationID: cid,
				SenderID:       senderID,
				Receivers:      receivers,
				BuyerName:      buyerName,
				ItemID:         itemID,
				Content:        text,
				MsgType:        msgType,
				Payload:        outPayload,
				TimestampMS:    tsMS,
				OrderID:        orderID,
				IsPaidEvent:    isPaid,
				AmountCNY:      amountCNY,
				UnreadCount:    unreadPtr,
				HasReadStatus:  hasReadStatus,
			}
		}
	}
	return nil
}

func decodeStateObjects(raw any) []map[string]any {
	if raw == nil {
		return nil
	}
	if slice, ok := raw.([]any); ok {
		var out []map[string]any
		for _, item := range slice {
			if m := decodeContentBlob(item); len(m) > 0 {
				out = append(out, m)
			}
		}
		return out
	}
	if m := decodeContentBlob(raw); len(m) > 0 {
		return []map[string]any{m}
	}
	return nil
}

// ExtractWSStateEvents parses non-message LWP WebSocket push packages from syncPushPackage.data:
//   - objectType 40103: MsgReadToSenderEventModel / MsgReadToSenderListEventModel (peer read receipt)
//   - objectType 40104: MsgRecallEventModel (message recall)
//   - objectType 40004 / 40102: ConvClearRedPoint / MsgReadToReader (self read across devices)
func ExtractWSStateEvents(rawFrame any) []LiveWSStateEvent {
	frame := normalizeRawFrame(rawFrame)
	if frame == nil {
		return nil
	}
	var packages []any
	if body := asMap(frame["body"]); body != nil {
		packages = asSlice(asMap(body["syncPushPackage"])["data"])
	} else if spp := asMap(frame["syncPushPackage"]); spp != nil {
		packages = asSlice(spp["data"])
	}
	if len(packages) == 0 {
		return nil
	}

	var events []LiveWSStateEvent
	for _, rawPkg := range packages {
		pm := asMap(rawPkg)
		if pm == nil {
			continue
		}
		ot := asInt(pm["objectType"])
		if ot != 40103 && ot != 40104 && ot != 40004 && ot != 40102 {
			continue
		}
		objs := decodeStateObjects(pm["data"])
		for _, obj := range objs {
			switch ot {
			case 40103:
				// MsgReadToSenderListEventModel (events / "1" as slice) OR single MsgReadToSenderEventModel ("1" as messageId string)
				var items []map[string]any
				if evSlice := asSlice(obj["events"]); len(evSlice) > 0 {
					for _, rawIt := range evSlice {
						if it := asMap(rawIt); it != nil {
							items = append(items, it)
						}
					}
				} else if evSlice := asSlice(obj["1"]); len(evSlice) > 0 {
					for _, rawIt := range evSlice {
						if it := asMap(rawIt); it != nil {
							items = append(items, it)
						}
					}
				} else {
					items = []map[string]any{obj}
				}
				for _, it := range items {
					msgID := normalizeIMMessageID(firstNonNil(it["messageId"], it["1"]))
					cid := stripGoofishDomain(firstNonEmpty(mapStr(it, "cid"), mapStr(it, "4")))
					unread := asInt(firstNonNil(it["unreadCount"], it["3"]))
					evMS := asInt64(firstNonNil(it["eventTime"], it["6"]))
					if msgID != "" && unread <= 0 {
						events = append(events, LiveWSStateEvent{
							Kind:           "peer_read",
							ConversationID: cid,
							MessageID:      msgID,
							UnreadCount:    unread,
							EventTimeMS:    evMS,
						})
					}
				}

			case 40104:
				msgID := normalizeIMMessageID(firstNonNil(obj["messageId"], obj["1"]))
				cid := stripGoofishDomain(firstNonEmpty(mapStr(obj, "cid"), mapStr(obj, "2")))
				opUID := stripGoofishDomain(firstNonEmpty(mapStr(obj, "operatorUid"), mapStr(obj, "4")))
				evMS := asInt64(firstNonNil(obj["eventTime"], obj["5"]))
				senderUID := stripGoofishDomain(firstNonEmpty(mapStr(obj, "senderUid"), mapStr(obj, "6")))
				createMS := asInt64(firstNonNil(obj["createAt"], obj["7"]))
				originText := ""
				if rf := asMap(firstNonNil(obj["recallFeature"], obj["8"])); rf != nil {
					if rfExt := parseJSONMap(firstNonNil(rf["extension"], rf["5"])); rfExt != nil {
						originText = strings.TrimSpace(firstNonEmpty(mapStr(rfExt, "textContent"), mapStr(rfExt, "originText")))
					}
					if opUID == "" {
						opUID = stripGoofishDomain(firstNonEmpty(mapStr(rf, "operatorUid"), mapStr(rf, "4")))
					}
				}
				if msgID != "" || cid != "" {
					events = append(events, LiveWSStateEvent{
						Kind:           "recall",
						ConversationID: cid,
						MessageID:      msgID,
						SenderUID:      senderUID,
						OperatorUID:    opUID,
						OriginText:     originText,
						CreateAtMS:     createMS,
						EventTimeMS:    evMS,
					})
				}

			case 40004:
				var items []map[string]any
				if evSlice := asSlice(obj["events"]); len(evSlice) > 0 {
					for _, rawIt := range evSlice {
						if it := asMap(rawIt); it != nil {
							items = append(items, it)
						}
					}
				} else if evSlice := asSlice(obj["1"]); len(evSlice) > 0 {
					for _, rawIt := range evSlice {
						if it := asMap(rawIt); it != nil {
							items = append(items, it)
						}
					}
				} else {
					items = []map[string]any{obj}
				}
				for _, it := range items {
					cid := stripGoofishDomain(firstNonEmpty(mapStr(it, "cid"), mapStr(it, "1")))
					msgID := normalizeIMMessageID(firstNonNil(it["messageId"], it["3"]))
					evMS := asInt64(firstNonNil(it["eventTime"], it["4"]))
					if cid != "" {
						events = append(events, LiveWSStateEvent{
							Kind:           "self_read",
							ConversationID: cid,
							MessageID:      msgID,
							EventTimeMS:    evMS,
						})
					}
				}

			case 40102:
				cid := stripGoofishDomain(firstNonEmpty(mapStr(obj, "cid"), mapStr(obj, "3")))
				evMS := asInt64(firstNonNil(obj["eventTime"], obj["5"]))
				var msgIDs []string
				for _, rawID := range asSlice(firstNonNil(obj["messageIds"], obj["1"])) {
					if id := normalizeIMMessageID(rawID); id != "" {
						msgIDs = append(msgIDs, id)
					}
				}
				if cid != "" || len(msgIDs) > 0 {
					events = append(events, LiveWSStateEvent{
						Kind:           "self_read",
						ConversationID: cid,
						MessageIDs:     msgIDs,
						EventTimeMS:    evMS,
					})
				}
			}
		}
	}
	return events
}

// ApplyWSStateEvents applies live WebSocket state events (40103 peer_read, 40104 recall,
// 40004/40102 self_read) to SQLite while respecting single-writer cursor safety.
func ApplyWSStateEvents(ctx context.Context, store *db.Store, accountDBID int64, myUID string, events []LiveWSStateEvent) {
	if store == nil || store.DB == nil || accountDBID <= 0 || len(events) == 0 {
		return
	}
	reader := store.Reader()
	myClean := stripGoofishDomain(myUID)
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	type rowTarget struct {
		id             int64
		conversationID string
		payloadJSON    string
		createdAt      string
	}

	for _, ev := range events {
		switch ev.Kind {
		case "peer_read":
			if ev.MessageID == "" || ev.UnreadCount > 0 {
				continue
			}
			readAtStr := nowStr
			if t := MSToTime(ev.EventTimeMS); t != nil {
				readAtStr = db.FormatUTCTime(*t)
			}
			likeSrv := `%"server_msg_id":"` + ev.MessageID + `"%`
			rows, err := reader.QueryContext(ctx, `
				SELECT id, conversation_id, COALESCE(payload_json, '{}'), COALESCE(created_at, '')
				FROM messages
				WHERE account_id = ?
				  AND (external_id = ? OR (external_id LIKE 'fulfill-%' AND payload_json LIKE ?))
			`, accountDBID, ev.MessageID, likeSrv)
			var targets []rowTarget
			if err == nil {
				for rows.Next() {
					var r rowTarget
					if rows.Scan(&r.id, &r.conversationID, &r.payloadJSON, &r.createdAt) == nil {
						targets = append(targets, r)
					}
				}
				_ = rows.Close()
			}
			if len(targets) == 0 {
				continue
			}
			var maxCreatedAt string
			convID := ev.ConversationID
			for _, t := range targets {
				merged := mergeMessagePayloadJSON(t.payloadJSON, map[string]any{
					"peer_read":    true,
					"peer_read_at": readAtStr,
				})
				_, _ = store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, merged, t.id)
				if convID == "" {
					convID = t.conversationID
				}
				if t.createdAt > maxCreatedAt {
					maxCreatedAt = t.createdAt
				}
			}
			// In 1:1 chat, reading message N implies earlier unread outbound messages were also viewed.
			if convID != "" && maxCreatedAt != "" {
				eRows, eErr := reader.QueryContext(ctx, `
					SELECT id, COALESCE(payload_json, '{}')
					FROM messages
					WHERE account_id = ? AND conversation_id = ? AND direction = 'out'
					  AND created_at <= ? AND payload_json LIKE '%"peer_read":false%'
				`, accountDBID, convID, maxCreatedAt)
				var earlier []rowTarget
				if eErr == nil {
					for eRows.Next() {
						var r rowTarget
						if eRows.Scan(&r.id, &r.payloadJSON) == nil {
							earlier = append(earlier, r)
						}
					}
					_ = eRows.Close()
				}
				for _, r := range earlier {
					merged := mergeMessagePayloadJSON(r.payloadJSON, map[string]any{
						"peer_read":    true,
						"peer_read_at": readAtStr,
					})
					_, _ = store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, merged, r.id)
				}
			}

		case "recall":
			recalledAtStr := nowStr
			if t := MSToTime(ev.EventTimeMS); t != nil {
				recalledAtStr = db.FormatUTCTime(*t)
			}
			patch := map[string]any{
				"recalled":    true,
				"recalled_at": recalledAtStr,
			}
			if ev.OperatorUID != "" {
				patch["recalled_by"] = ev.OperatorUID
			}
			if ev.OriginText != "" {
				patch["origin_text"] = ev.OriginText
			}
			isMe := myClean != "" && (ev.SenderUID == myClean || (ev.SenderUID == "" && ev.OperatorUID == myClean))
			if ev.SenderUID != "" || ev.OperatorUID != "" {
				if isMe {
					patch["recalled_direction"] = "out"
				} else {
					patch["recalled_direction"] = "in"
				}
			}

			var targets []rowTarget
			if ev.MessageID != "" {
				likeSrv := `%"server_msg_id":"` + ev.MessageID + `"%`
				rows, err := reader.QueryContext(ctx, `
					SELECT id, conversation_id, COALESCE(payload_json, '{}'), COALESCE(created_at, '')
					FROM messages
					WHERE account_id = ?
					  AND (external_id = ? OR (external_id LIKE 'fulfill-%' AND payload_json LIKE ?))
				`, accountDBID, ev.MessageID, likeSrv)
				if err == nil {
					for rows.Next() {
						var r rowTarget
						if rows.Scan(&r.id, &r.conversationID, &r.payloadJSON, &r.createdAt) == nil {
							targets = append(targets, r)
						}
					}
					_ = rows.Close()
				}
			}
			// Fallback: match within ±5s of CreateAtMS in the same conversation.
			if len(targets) == 0 && ev.ConversationID != "" && ev.CreateAtMS > 0 {
				if ct := MSToTime(ev.CreateAtMS); ct != nil {
					winStart := db.FormatUTCTime(ct.Add(-5 * time.Second))
					winEnd := db.FormatUTCTime(ct.Add(5 * time.Second))
					wantDir := "in"
					if isMe {
						wantDir = "out"
					}
					rows, err := reader.QueryContext(ctx, `
						SELECT id, conversation_id, COALESCE(payload_json, '{}'), COALESCE(created_at, '')
						FROM messages
						WHERE account_id = ? AND conversation_id = ? AND direction = ?
						  AND created_at BETWEEN ? AND ?
						ORDER BY id DESC LIMIT 1
					`, accountDBID, ev.ConversationID, wantDir, winStart, winEnd)
					if err == nil {
						for rows.Next() {
							var r rowTarget
							if rows.Scan(&r.id, &r.conversationID, &r.payloadJSON, &r.createdAt) == nil {
								targets = append(targets, r)
							}
						}
						_ = rows.Close()
					}
				}
			}

			convID := ev.ConversationID
			var targetCreatedAt string
			if len(targets) > 0 {
				for _, t := range targets {
					merged := mergeMessagePayloadJSON(t.payloadJSON, patch)
					_, _ = store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, merged, t.id)
					if convID == "" {
						convID = t.conversationID
					}
					if t.createdAt > targetCreatedAt {
						targetCreatedAt = t.createdAt
					}
				}
			} else if convID != "" && ev.MessageID != "" {
				msgTime := nowUTC
				if ct := MSToTime(ev.CreateAtMS); ct != nil {
					msgTime = *ct
				}
				targetCreatedAt = db.FormatUTCTime(msgTime)
				_, _ = UpsertChatMessage(ctx, store, accountDBID, NormalizedMessage{
					ExternalID: ev.MessageID,
					SessionID:  convID,
					SenderID:   firstNonEmpty(ev.SenderUID, ev.OperatorUID),
					Direction:  "system",
					Content:    "[撤回了一条消息]",
					Type:       "withdraw",
					Payload:    patch,
					CreatedAt:  &msgTime,
				}, "live")
			}

			if convID != "" {
				var latestID int64
				var latestCreatedAt string
				_ = reader.QueryRowContext(ctx, `
					SELECT id, COALESCE(created_at, '') FROM messages
					WHERE account_id = ? AND conversation_id = ?
					ORDER BY created_at DESC, id DESC LIMIT 1
				`, accountDBID, convID).Scan(&latestID, &latestCreatedAt)
				isLatest := false
				for _, t := range targets {
					if t.id == latestID {
						isLatest = true
						break
					}
				}
				if !isLatest && targetCreatedAt != "" && (latestCreatedAt == "" || targetCreatedAt >= latestCreatedAt) {
					isLatest = true
				}
				if isLatest {
					_, _ = store.DB.ExecContext(ctx, `
						UPDATE chat_conversations
						SET last_message = '[撤回了一条消息]', updated_at = ?
						WHERE account_id = ? AND conversation_id = ?
					`, nowStr, accountDBID, convID)
				}
			}

		case "self_read":
			if ev.ConversationID != "" {
				_, _ = store.DB.ExecContext(ctx, `
					UPDATE chat_conversations
					SET unread_count = 0, last_read_at = ?, updated_at = ?
					WHERE account_id = ? AND conversation_id = ?
				`, nowStr, nowStr, accountDBID, ev.ConversationID)
			}
			for _, mid := range ev.MessageIDs {
				if mid == "" {
					continue
				}
				var id int64
				var payloadJSON string
				if err := reader.QueryRowContext(ctx, `
					SELECT id, COALESCE(payload_json, '{}') FROM messages
					WHERE account_id = ? AND external_id = ?
				`, accountDBID, mid).Scan(&id, &payloadJSON); err == nil && id > 0 {
					merged := mergeMessagePayloadJSON(payloadJSON, map[string]any{"self_read": true})
					_, _ = store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, merged, id)
				}
			}
		}
	}
}

func normalizeRawFrame(raw any) map[string]any {
	switch x := raw.(type) {
	case map[string]any:
		return x
	case []byte:
		return normalizeRawFrame(string(x))
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		if strings.HasPrefix(s, "{") {
			return parseJSONMap(s)
		}
		if pkg := decodeStringPayload(s); pkg != nil {
			return map[string]any{"body": map[string]any{"syncPushPackage": map[string]any{"data": []any{pkg}}}}
		}
	}
	return nil
}

func decodePackageEntry(entry any) map[string]any {
	switch x := entry.(type) {
	case map[string]any:
		if asMap(x["1"]) != nil {
			return x
		}
		if x["10"] != nil || (x["2"] != nil && x["6"] != nil) {
			return map[string]any{"1": x}
		}
		if rawData := x["data"]; rawData != nil {
			return decodePackageEntry(rawData)
		}
	case string:
		return decodeStringPayload(x)
	}
	return nil
}

func decodeStringPayload(raw string) map[string]any {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "{") {
		if m := parseJSONMap(s); m != nil {
			return decodePackageEntry(m)
		}
		return nil
	}
	// 1. Try Base64 JSON
	padded := s
	if mod := len(padded) % 4; mod != 0 {
		padded += strings.Repeat("=", 4-mod)
	}
	if decoded, err := base64.StdEncoding.DecodeString(padded); err == nil {
		var m map[string]any
		if err := UnmarshalJSONPreserveInts(decoded, &m); err == nil && m != nil {
			return decodePackageEntry(m)
		}
	}
	// 2. Try Base64 + MsgPack
	if decJSON, err := DecryptMsgPack(s); err == nil {
		if m := parseJSONMap(decJSON); m != nil {
			return decodePackageEntry(m)
		}
	}
	return nil
}

func decodeContentBlob(v any) map[string]any {
	if m := asMap(v); m != nil {
		return m
	}
	s := strings.TrimSpace(asString(v))
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "{") {
		return parseJSONMap(s)
	}
	padded := s
	if mod := len(padded) % 4; mod != 0 {
		padded += strings.Repeat("=", 4-mod)
	}
	if decoded, err := base64.StdEncoding.DecodeString(padded); err == nil {
		if m := parseJSONMap(string(decoded)); m != nil {
			return m
		}
	}
	if decJSON, err := DecryptMsgPack(s); err == nil {
		return parseJSONMap(decJSON)
	}
	return nil
}
