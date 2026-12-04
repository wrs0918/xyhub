package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	IMSessionSyncAPI = "mtop.taobao.idlemessage.pc.session.sync"
	IMMessageSyncAPI = "mtop.taobao.idlemessage.pc.message.sync"
	IMLoginUserAPI   = "mtop.taobao.idlemessage.pc.loginuser.get"

	CTText        = 1
	CTImage       = 2
	CTVideo       = 4
	CTTextCard    = 6
	CTTip         = 14
	CTTransfer    = 17
	CTDXCardA     = 25
	CTDXCardB     = 26
	CTWithdraw    = 27
	CTEmptySystem = 32
)

var (
	htmlTagRe = regexp.MustCompile(`<[^>]+>`)
	orderKeys = []string{"orderId", "bizOrderId", "tradeId", "tid", "order_id"}
	amountRe  = regexp.MustCompile(`(?:实付款?|付款金额|总价|金额|¥|￥)\s*([0-9]+(?:\.[0-9]{1,2})?)`)

	paidPositiveMarkers = []string{
		"[买家已付款]",
		"[我已付款，等待你发货]",
		"我已付款，等待你发货",
		"买家已付款",
		"等待卖家发货",
		"买家付款成功",
		"已付款，待发货",
		"WAIT_SELLER_SEND_GOODS",
	}
	paidNegativeMarkers = []string{
		"等待买家付款",
		"买家已拍下，待付款",
		"拍下待付款",
		"未付款",
		"交易关闭",
		"已关闭",
		"已退款",
		"退款成功",
	}
)

// NormalizedSession represents a Goofish IM conversation from pc.session.sync v3.0.
type NormalizedSession struct {
	ConversationID string     `json:"conversation_id"`
	Role           string     `json:"role"` // seller | buyer
	PeerID         string     `json:"peer_id"`
	PeerNick       string     `json:"peer_nick"`
	PeerAvatar     string     `json:"peer_avatar"`
	ItemID         string     `json:"item_id"`
	ItemTitle      string     `json:"item_title"`
	ItemImage      string     `json:"item_image"`
	LastMessage    string     `json:"last_message"`
	LastMessageAt  *time.Time `json:"last_message_at"`
	Unread         int        `json:"unread"`
	Version        int64      `json:"version"`
	SortIndex      int64      `json:"sort_index"`
}

// NormalizedMessage represents a Goofish IM message from pc.message.sync v1.0.
type NormalizedMessage struct {
	ExternalID  string         `json:"external_id"`
	Type        string         `json:"type"`
	ContentType int            `json:"content_type"`
	Content     string         `json:"content"`
	Payload     map[string]any `json:"payload"`
	SenderID    string         `json:"sender_id"`
	SenderNick  string         `json:"sender_nick"`
	Direction   string         `json:"direction"` // in | out | system
	CreatedAt   *time.Time     `json:"created_at"`
	TimestampMS int64          `json:"timestamp_ms"`
	Version     int64          `json:"version"`
	OrderNo     string         `json:"order_no"`
	ItemID      string         `json:"item_id"`
	SessionID   string         `json:"session_id"`
}

// SessionsPageResult is returned by FetchSessionsPage.
type SessionsPageResult struct {
	Success        bool                `json:"success"`
	Error          string              `json:"error"`
	SessionExpired bool                `json:"session_expired"`
	RiskBlocked    bool                `json:"risk_blocked"`
	Items          []NormalizedSession `json:"items"`
	HasMore        bool                `json:"has_more"`
	NextSortIndex  int64               `json:"next_sort_index"`
	NextSessionID  string              `json:"next_session_id"`
	Cookie         string              `json:"-"`
}

// MessagesPageResult is returned by FetchMessagesPage.
type MessagesPageResult struct {
	Success        bool                `json:"success"`
	Error          string              `json:"error"`
	SessionExpired bool                `json:"session_expired"`
	RiskBlocked    bool                `json:"risk_blocked"`
	Items          []NormalizedMessage `json:"items"`
	HasMore        bool                `json:"has_more"`
	NextVersion    int64               `json:"next_version"`
	Cookie         string              `json:"-"`
}

// LiveChatEvent is extracted from a live LWP WebSocket push frame (MsgPack or JSON).
type LiveChatEvent struct {
	ExternalID     string   `json:"external_id"`
	ConversationID string   `json:"conversation_id"`
	SenderID       string   `json:"sender_id"`
	BuyerName      string   `json:"buyer_name"`
	ItemID         string   `json:"item_id"`
	Content        string   `json:"content"`
	OrderID        string   `json:"order_id"`
	IsPaidEvent    bool     `json:"is_paid_event"`
	AmountCNY      *float64 `json:"amount_cny"`
}

// MSToTime converts an epoch millisecond (or second) timestamp to *time.Time in UTC.
func MSToTime(v any) *time.Time {
	ms := asInt64(v)
	if ms <= 0 {
		return nil
	}
	if ms < 10_000_000_000 {
		ms *= 1000
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

// StripHTML strips HTML tags and unescapes entities.
func StripHTML(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.TrimSpace(html.UnescapeString(htmlTagRe.ReplaceAllString(s, "")))
}

// OrderNoFromURL extracts an order ID from fleamarket:// or https:// card URLs.
func OrderNoFromURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	for _, k := range orderKeys {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	if strings.Contains(rawURL, "order_detail") {
		if v := strings.TrimSpace(q.Get("id")); v != "" {
			return v
		}
	}
	return ""
}

func maskUID(uid string) string {
	clean := strings.TrimSpace(uid)
	if len(clean) >= 2 && !strings.Contains(clean, "*") {
		return clean[:1] + "***" + clean[len(clean)-1:]
	}
	return clean
}

// NormalizeSession normalizes one pc.session.sync entry into NormalizedSession.
// Item title is resolved from itemInfo.title or attributeMap["squadName_<ownerUid>"].
func NormalizeSession(entry map[string]any, myIDs map[string]bool) *NormalizedSession {
	if entry == nil {
		return nil
	}
	sess := asMap(entry["session"])
	if sess == nil {
		sess = entry
	}
	sessionID := strings.TrimSpace(asString(sess["sessionId"]))
	if sessionID == "" {
		return nil
	}

	msgNode := asMap(entry["message"])
	summary := asMap(msgNode["summary"])
	owner := asMap(sess["ownerInfo"])
	user := asMap(sess["userInfo"])
	item := asMap(sess["itemInfo"])
	itemSeller := mapStr(asMap(item["sellerInfo"]), "userId")
	ownerID := mapStr(owner, "userId")
	userID := mapStr(user, "userId")

	role := "buyer"
	peer := owner
	if ownerID != "" && myIDs[ownerID] {
		role = "seller"
		peer = user
	} else if userID != "" && myIDs[userID] {
		role = "buyer"
		peer = owner
	} else if itemSeller != "" && myIDs[itemSeller] {
		role = "seller"
		peer = user
	}

	attrs := asMap(sess["attributeMap"])
	itemID := firstNonEmpty(mapStr(item, "itemId"), mapStr(attrs, "itemId"))
	squadKey := ""
	if ownerID != "" {
		squadKey = "squadName_" + ownerID
	}
	itemTitle := firstNonEmpty(mapStr(item, "title"), mapStr(attrs, squadKey))

	unread := asInt(summary["unread"])
	if unread < 0 {
		unread = 0
	}

	return &NormalizedSession{
		ConversationID: sessionID,
		Role:           role,
		PeerID:         mapStr(peer, "userId"),
		PeerNick:       firstNonEmpty(mapStr(peer, "fishNick"), mapStr(peer, "nick")),
		PeerAvatar:     mapStr(peer, "logo"),
		ItemID:         itemID,
		ItemTitle:      itemTitle,
		ItemImage:      mapStr(item, "mainPic"),
		LastMessage:    StripHTML(asString(summary["summary"])),
		LastMessageAt:  MSToTime(summary["ts"]),
		Unread:         unread,
		Version:        asInt64(summary["version"]),
		SortIndex:      asInt64(summary["sortIndex"]),
	}
}

// NormalizeMessage normalizes one pc.message.sync message, restoring masked userIds
// from needDecryptKeys using sessionInfo.ownerInfo / userInfo + unmasked myIDs & peerID.
func NormalizeMessage(raw map[string]any, myIDs map[string]bool, role, peerID string) *NormalizedMessage {
	if raw == nil {
		return nil
	}
	content := asMap(raw["content"])
	ct := -1
	if content != nil && content["contentType"] != nil {
		ct = asInt(content["contentType"])
	}
	ext := parseJSONMap(raw["extJson"])
	sender := asMap(raw["senderInfo"])
	sess := asMap(raw["sessionInfo"])
	isMe, senderID := resolveSender(sender, sess, myIDs, role, peerID)
	senderNick := firstNonEmpty(mapStr(sender, "fishNick"), mapStr(sender, "nick"))
	version := asInt64(raw["version"])
	sessionID := mapStr(sess, "sessionId")

	externalID := firstNonEmpty(mapStr(ext, "messageId"), asString(raw["messageUuid"]))
	if externalID == "" && sessionID != "" && version > 0 {
		externalID = fmt.Sprintf("v-%s-%d", sessionID, version)
	}
	if externalID == "" {
		return nil
	}

	payload := make(map[string]any)
	text := ""
	msgType := "unknown"
	orderNo := ""
	itemID := ""

	switch ct {
	case CTText:
		msgType = "text"
		text = mapStr(asMap(content["text"]), "text")
	case CTImage:
		msgType = "image"
		pics := asSlice(asMap(content["image"])["pics"])
		var urls []string
		for i, p := range pics {
			if pm := asMap(p); pm != nil {
				if u := mapStr(pm, "url"); u != "" {
					urls = append(urls, u)
				}
				if i == 0 {
					payload["width"] = pm["width"]
					payload["height"] = pm["height"]
				}
			}
		}
		payload["urls"] = urls
		text = "[图片]"
	case CTVideo:
		msgType = "video"
		vid := asMap(content["video"])
		var urls []string
		if u := mapStr(vid, "url"); u != "" {
			urls = append(urls, u)
		}
		payload["urls"] = urls
		payload["snapshot"] = mapStr(vid, "snapshot")
		payload["duration"] = vid["duration"]
		text = "[视频]"
	case CTTip:
		msgType = "tip"
		text = StripHTML(mapStr(asMap(content["tip"]), "tip"))
	case CTTextCard:
		msgType = "card"
		card := asMap(content["textCard"])
		title := StripHTML(mapStr(card, "title"))
		body := StripHTML(mapStr(card, "content"))
		text = strings.TrimSpace(title + " " + body)
		payload["title"] = title
		payload["desc"] = body
		col := &cardCollected{}
		collectCard(card, col)
		payload["url"] = col.url
		orderNo = col.orderNo
	case CTDXCardA, CTDXCardB:
		msgType = "card"
		col := &cardCollected{}
		collectCard(asMap(content["dxCard"]), col)
		if len(col.texts) > 0 {
			limit := len(col.texts)
			if limit > 4 {
				limit = 4
			}
			text = strings.Join(col.texts[:limit], " · ")
			payload["title"] = col.texts[0]
			if limit > 1 {
				payload["desc"] = strings.Join(col.texts[1:limit], " ")
			}
		} else {
			text = "[卡片消息]"
		}
		payload["url"] = col.url
		orderNo = col.orderNo
		itemID = col.itemID
	case CTTransfer:
		msgType = "transfer"
		tr := asMap(content["transfer"])
		title := StripHTML(mapStr(tr, "title"))
		body := StripHTML(mapStr(tr, "content"))
		text = firstNonEmpty(strings.TrimSpace(title+" "+body), "[系统通知]")
		pageURL := mapStr(asMap(asMap(tr["action"])["page"]), "url")
		payload["title"] = title
		payload["desc"] = body
		payload["url"] = pageURL
		orderNo = OrderNoFromURL(pageURL)
	case CTWithdraw:
		msgType = "withdraw"
		wd := asMap(content["withdrawTip"])
		text = firstNonEmpty(mapStr(wd, "withdrawText"), "[撤回了一条消息]")
		payload["origin_text"] = mapStr(asMap(asMap(wd["originContent"])["text"]), "text")
	case CTEmptySystem:
		msgType = "tip"
		text = "[系统消息]"
	default:
		text = fmt.Sprintf("[暂不支持的消息类型 %d]", ct)
	}

	if args := asMap(raw["args"]); args != nil && orderNo == "" {
		for _, k := range orderKeys {
			if v := mapStr(args, k); v != "" {
				orderNo = v
				break
			}
		}
	}
	if orderNo != "" {
		payload["order_no"] = orderNo
	}
	if itemID != "" {
		payload["item_id"] = itemID
	}

	direction := "system"
	if msgType == "text" || msgType == "image" || msgType == "video" {
		if isMe {
			direction = "out"
		} else {
			direction = "in"
		}
	}

	return &NormalizedMessage{
		ExternalID:  externalID,
		Type:        msgType,
		ContentType: ct,
		Content:     text,
		Payload:     payload,
		SenderID:    senderID,
		SenderNick:  senderNick,
		Direction:   direction,
		CreatedAt:   MSToTime(raw["timeStamp"]),
		TimestampMS: asInt64(raw["timeStamp"]),
		Version:     version,
		OrderNo:     orderNo,
		ItemID:      itemID,
		SessionID:   sessionID,
	}
}

// FetchSessionsPage calls mtop.taobao.idlemessage.pc.session.sync v3.0.
func FetchSessionsPage(ctx context.Context, cookie string, myIDs map[string]bool, fetchNum int, sortIndex int64, sessionID string, opts *MTOPOptions) *SessionsPageResult {
	if fetchNum <= 0 {
		fetchNum = 30
	}
	if fetchNum > 50 {
		fetchNum = 50
	}
	reqData := map[string]any{
		"sessionTypes": "[1]",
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
		senderID := strings.SplitN(firstNonEmpty(mapStr(meta, "senderUserId"), mapStr(meta, "fromId")), "@", 2)[0]
		buyerName := firstNonEmpty(mapStr(meta, "reminderTitle"), mapStr(meta, "senderNick"), mapStr(meta, "buyerNick"), mapStr(meta, "nick"))
		cid := strings.SplitN(firstNonEmpty(asString(message["2"]), mapStr(meta, "cid")), "@", 2)[0]

		externalID := firstNonEmpty(
			mapStr(bizTag, "messageId"),
			mapStr(extJSON, "messageId"),
			mapStr(meta, "messageId"),
			asString(message["3"]),
		)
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

		extraTexts := []string{mapStr(bizTag, "taskName"), mapStr(extJSON, "taskName")}
		payload3 := asMap(asMap(message["6"])["3"])
		for _, blobKey := range []string{"5", "1", "2"} {
			rawBlob := payload3[blobKey]
			if rawBlob == nil {
				continue
			}
			decoded := decodeContentBlob(rawBlob)
			if len(decoded) == 0 {
				continue
			}
			contentNode := asMap(decoded["content"])
			if contentNode == nil {
				contentNode = decoded
			}
			if asInt(contentNode["contentType"]) == 1 {
				if t := mapStr(asMap(contentNode["text"]), "text"); t != "" {
					text = t
				}
			} else if asInt(contentNode["contentType"]) == 101 {
				if customData := asMap(contentNode["custom"])["data"]; customData != nil {
					inner := decodeContentBlob(customData)
					if t := mapStr(asMap(inner["text"]), "text"); t != "" {
						text = t
					}
				}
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

		if amountCNY == nil {
			allTexts := append([]string{text, reminderContent}, extraTexts...)
			for _, ct := range allTexts {
				if m := amountRe.FindStringSubmatch(ct); len(m) >= 2 {
					if amt, ok := parseEventAmount(m[1], false); ok {
						amountCNY = &amt
						break
					}
				}
			}
		}

		isPaid := detectPaidEvent(append([]string{reminderContent, text}, extraTexts...)...)
		if text != "" && senderID != "" && cid != "" {
			return &LiveChatEvent{
				ExternalID:     externalID,
				ConversationID: cid,
				SenderID:       senderID,
				BuyerName:      buyerName,
				ItemID:         itemID,
				Content:        text,
				OrderID:        orderID,
				IsPaidEvent:    isPaid,
				AmountCNY:      amountCNY,
			}
		}
	}
	return nil
}

// UpsertChatConversation persists a NormalizedSession to chat_conversations.
func UpsertChatConversation(ctx context.Context, store *db.Store, accountDBID int64, s NormalizedSession) error {
	if store == nil || store.DB == nil || s.ConversationID == "" {
		return nil
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	lastAt := db.FormatUTCTimePtr(s.LastMessageAt)
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations
		(account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar, item_id, item_title, item_image,
		 last_message, last_message_at, unread_count, platform_version, sort_index, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
			unread_count = excluded.unread_count,
			platform_version = MAX(chat_conversations.platform_version, excluded.platform_version),
			sort_index = MAX(chat_conversations.sort_index, excluded.sort_index),
			updated_at = excluded.updated_at
	`, accountDBID, s.ConversationID, s.Role, s.PeerID, s.PeerNick, s.PeerAvatar, s.ItemID, s.ItemTitle, s.ItemImage,
		s.LastMessage, lastAt, s.Unread, s.Version, s.SortIndex, nowStr, nowStr)
	return err
}

// UpsertChatMessage persists a NormalizedMessage to messages (deduplicated by external_id).
func UpsertChatMessage(ctx context.Context, store *db.Store, accountDBID int64, m NormalizedMessage, source string) (inserted bool, err error) {
	if store == nil || store.DB == nil || m.ExternalID == "" {
		return false, nil
	}
	payloadBytes, _ := json.Marshal(m.Payload)
	created := db.NowUTC()
	if m.CreatedAt != nil {
		created = *m.CreatedAt
	}
	res, err := store.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO messages
		(account_id, external_id, conversation_id, sender_id, buyer_name, item_id, direction, content,
		 handled, created_at, msg_type, source, payload_json, sender_nick, platform_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)
	`, accountDBID, m.ExternalID, m.SessionID, m.SenderID, m.SenderNick, m.ItemID, m.Direction, m.Content,
		db.FormatUTCTime(created), m.Type, firstNonEmpty(source, "sync"), string(payloadBytes), m.SenderNick, m.Version)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

// --- internal helpers ---

type cardCollected struct {
	texts   []string
	seen    map[string]bool
	url     string
	orderNo string
	itemID  string
}

func collectCard(node any, out *cardCollected) {
	if out.seen == nil {
		out.seen = make(map[string]bool)
	}
	switch x := node.(type) {
	case map[string]any:
		for k, v := range x {
			if s, ok := v.(string); ok {
				switch k {
				case "title", "subTitle", "desc", "text", "content":
					if cleaned := StripHTML(s); cleaned != "" && !out.seen[cleaned] {
						out.seen[cleaned] = true
						out.texts = append(out.texts, cleaned)
					}
				case "targetUrl", "jumpUrl", "url", "actionUrl":
					if out.url == "" && (strings.HasPrefix(s, "fleamarket://") || strings.HasPrefix(s, "http")) && !strings.Contains(s, "dinamicx") {
						out.url = s
					}
					if oid := OrderNoFromURL(s); oid != "" && out.orderNo == "" {
						out.orderNo = oid
					}
					if k == "url" && strings.HasPrefix(s, "fleamarket://item") {
						if u, err := url.Parse(s); err == nil {
							if id := u.Query().Get("id"); id != "" && out.itemID == "" {
								out.itemID = id
							}
						}
					}
				}
			} else {
				collectCard(v, out)
			}
		}
	case []any:
		for _, item := range x {
			collectCard(item, out)
		}
	}
}

func resolveSender(sender, sess map[string]any, myIDs map[string]bool, role, peerID string) (bool, string) {
	rawSID := mapStr(sender, "userId")
	var cleanMyIDs []string
	myMasks := make(map[string]bool)
	for id := range myIDs {
		c := strings.TrimSpace(id)
		if c == "" {
			continue
		}
		myMasks[c] = true
		if !strings.Contains(c, "*") {
			cleanMyIDs = append(cleanMyIDs, c)
			myMasks[maskUID(c)] = true
		}
	}
	sort.Strings(cleanMyIDs)
	primaryMe := ""
	if len(cleanMyIDs) > 0 {
		primaryMe = cleanMyIDs[0]
	}

	if rawSID != "" && myIDs[rawSID] && !strings.Contains(rawSID, "*") {
		return true, rawSID
	}
	if peerID != "" && rawSID == peerID {
		return false, rawSID
	}

	owner := asMap(sess["ownerInfo"])
	user := asMap(sess["userInfo"])
	effRole := role
	if effRole != "seller" && effRole != "buyer" && (owner != nil || user != nil) {
		oUID := mapStr(owner, "userId")
		uUID := mapStr(user, "userId")
		oMatch := oUID != "" && myMasks[oUID]
		uMatch := uUID != "" && myMasks[uUID]
		if oMatch && !uMatch {
			effRole = "seller"
		} else if uMatch && !oMatch {
			effRole = "buyer"
		}
	}

	isMe := false
	if (effRole == "seller" || effRole == "buyer") && (owner != nil || user != nil) {
		meNode, peerNode := owner, user
		if effRole == "buyer" {
			meNode, peerNode = user, owner
		}
		sSig := nodeSig(sender)
		meSig := nodeSig(meNode)
		peerSig := nodeSig(peerNode)
		if sSig == meSig && sSig != peerSig {
			isMe = true
		} else if sSig == peerSig && sSig != meSig {
			isMe = false
		} else if sSig[0] != "" && sSig[0] == meSig[0] && sSig[0] != peerSig[0] {
			isMe = true
		} else if sSig[1] != "" && sSig[1] == meSig[1] && sSig[1] != peerSig[1] {
			isMe = true
		}
	} else if rawSID != "" && myMasks[rawSID] {
		peerMask := ""
		if peerID != "" {
			peerMask = maskUID(peerID)
		}
		if rawSID != peerMask {
			isMe = true
		}
	}

	resolved := rawSID
	if resolved == "" || strings.Contains(resolved, "*") {
		if isMe && primaryMe != "" {
			resolved = primaryMe
		} else if !isMe && peerID != "" && !strings.Contains(peerID, "*") {
			resolved = peerID
		}
	}
	return isMe, resolved
}

func nodeSig(m map[string]any) [3]string {
	return [3]string{
		mapStr(m, "userId"),
		firstNonEmpty(mapStr(m, "fishNick"), mapStr(m, "nick")),
		mapStr(m, "logo"),
	}
}

func parseJSONMap(v any) map[string]any {
	if m := asMap(v); m != nil {
		return m
	}
	s := strings.TrimSpace(asString(v))
	if !strings.HasPrefix(s, "{") {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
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
		if err := json.Unmarshal(decoded, &m); err == nil && m != nil {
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

type walkedMeta struct {
	orderID   string
	itemID    string
	amountCNY *float64
	texts     []string
}

func walkPayloadMetadata(node any) walkedMeta {
	var out walkedMeta
	var visit func(any)
	visit = func(cur any) {
		switch x := cur.(type) {
		case map[string]any:
			for k, v := range x {
				kl := strings.ToLower(k)
				switch kl {
				case "bizorderid", "orderid", "tid", "order_id":
					if out.orderID == "" {
						if s := strings.TrimSpace(asString(v)); s != "" {
							out.orderID = s
						}
					}
				case "itemid", "item_id", "idleitemid":
					if out.itemID == "" {
						if s := strings.TrimSpace(asString(v)); s != "" {
							out.itemID = s
						}
					}
				case "targeturl", "actionurl", "url", "jumpurl", "reminderurl":
					if s, ok := v.(string); ok {
						ui, uo := extractQueryIDs(s)
						if ui != "" && out.itemID == "" {
							out.itemID = ui
						}
						if uo != "" && out.orderID == "" {
							out.orderID = uo
						}
					}
				case "actualpayfeeincent", "payfeeincent", "totalfeeincent", "priceincent":
					if out.amountCNY == nil {
						if amt, ok := parseEventAmount(v, true); ok {
							out.amountCNY = &amt
						}
					}
				case "actualpayfee", "payfee", "amount", "totalprice", "price":
					if out.amountCNY == nil {
						if amt, ok := parseEventAmount(v, false); ok {
							out.amountCNY = &amt
						}
					}
				case "title", "statustext", "tipinfo", "maintitle", "subtitle":
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						out.texts = append(out.texts, strings.TrimSpace(s))
					}
				}
				visit(v)
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		}
	}
	visit(node)
	return out
}

func extractQueryIDs(rawURL string) (itemID, orderID string) {
	if rawURL == "" {
		return "", ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", ""
	}
	q := u.Query()
	for _, k := range []string{"itemId", "item_id", "idleItemId"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			itemID = v
			break
		}
	}
	for _, k := range []string{"orderId", "bizOrderId", "tid", "order_id"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			orderID = v
			break
		}
	}
	if orderID == "" && strings.Contains(rawURL, "order_detail") {
		orderID = strings.TrimSpace(q.Get("id"))
	}
	return itemID, orderID
}

func parseEventAmount(v any, inCent bool) (float64, bool) {
	if v == nil {
		return 0, false
	}
	if _, isBool := v.(bool); isBool {
		return 0, false
	}
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	default:
		s := strings.TrimSpace(strings.TrimLeft(asString(v), "¥￥"))
		if s == "" {
			return 0, false
		}
		var err error
		f, err = strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
	}
	if inCent {
		f /= 100.0
	}
	if f <= 0 {
		return 0, false
	}
	return math.Round(f*100) / 100, true
}

func detectPaidEvent(texts ...string) bool {
	combined := strings.Join(texts, " ")
	if strings.TrimSpace(combined) == "" {
		return false
	}
	if containsAny(combined, paidNegativeMarkers) {
		return false
	}
	return containsAny(combined, paidPositiveMarkers)
}
