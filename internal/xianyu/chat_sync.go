package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"log/slog"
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
	IMSessionSyncAPI   = "mtop.taobao.idlemessage.pc.session.sync"
	IMMessageSyncAPI   = "mtop.taobao.idlemessage.pc.message.sync"
	IMLoginUserAPI     = "mtop.taobao.idlemessage.pc.loginuser.get"
	IMUserQueryPCAPI   = "mtop.taobao.idlemessage.pc.user.query"
	IMUserQueryBaseAPI = "mtop.taobao.idlemessage.user.query"

	CTText        = 1
	CTImage       = 2
	CTAudio       = 3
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

	peerNickBlacklist = map[string]bool{
		"交易消息":          true,
		"系统消息":          true,
		"卡片消息":          true,
		"我完成了评价":        true,
		"对方完成了评价":       true,
		"快给ta一个评价吧～":    true,
		"卖家已发货":         true,
		"买家已付款":         true,
		"买家已确认收货":       true,
		"等待您发货":         true,
		"超时未付款，系统关闭了订单": true,
	}
	peerNickRejectSubstrings = []string{
		"新消息",
		"交易成功",
		"自动捐出",
		"完成了评价",
		"评价吧",
		"系统关闭",
		"安全提醒",
		"等待买家",
		"等待卖家",
		"已发货",
		"已付款",
	}
	imUserInfoPaceDelay = 200 * time.Millisecond
)

func isValidPeerID(peerID, myUID string) bool {
	pid := stripGoofishDomain(peerID)
	if pid == "" || pid == "0" || !isAllDigits(pid) {
		return false
	}
	if myClean := stripGoofishDomain(myUID); myClean != "" && pid == myClean {
		return false
	}
	return true
}

func isValidPeerNick(name string) bool {
	s := strings.TrimSpace(name)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" || len([]rune(s)) > 24 {
		return false
	}
	if peerNickBlacklist[s] {
		return false
	}
	for _, sub := range peerNickRejectSubstrings {
		if strings.Contains(s, sub) {
			return false
		}
	}
	return !isAllDigits(s)
}

func normalizeMediaURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return s
	}
	return ""
}

func isLikelyAudioURL(raw string) bool {
	u := normalizeMediaURL(raw)
	if u == "" {
		return false
	}
	lower := strings.ToLower(u)
	if idx := strings.IndexAny(lower, "?#"); idx >= 0 {
		lower = lower[:idx]
	}
	for _, ext := range []string{".amr", ".wav", ".mp3", ".m4a", ".aac", ".ogg", ".opus", ".3gp", ".3gpp", ".spx", ".silk", ".flac"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func isMediaMsgType(t string) bool {
	return t == "audio" || t == "image" || t == "video"
}

func isMediaPlaceholder(content string) bool {
	switch strings.TrimSpace(content) {
	case "[语音]", "[语音消息]", "[图片]", "[图片消息]", "[视频]", "[视频消息]":
		return true
	}
	return false
}

func extractImagePayload(content map[string]any, payload map[string]any) {
	if content == nil || payload == nil {
		return
	}
	img := asMap(content["image"])
	pics := asSlice(img["pics"])
	var urls []string
	for i, p := range pics {
		if pm := asMap(p); pm != nil {
			if u := normalizeMediaURL(mapStr(pm, "url")); u != "" {
				urls = append(urls, u)
			}
			if i == 0 {
				payload["width"] = pm["width"]
				payload["height"] = pm["height"]
			}
		}
	}
	if len(urls) == 0 {
		if u := normalizeMediaURL(firstNonEmpty(mapStr(img, "url"), mapStr(content, "picUrl"), mapStr(content, "imageUrl"))); u != "" {
			urls = append(urls, u)
		}
	}
	payload["urls"] = urls
}

var audioURLKeys = []string{
	"url", "audioUrl", "voiceUrl", "downloadUrl", "mediaUrl",
	"amrUrl", "ossUrl", "playUrl", "fileUrl", "src",
}

func findFirstURLRecursive(node any, depth int) string {
	if node == nil || depth > 5 {
		return ""
	}
	switch x := node.(type) {
	case string:
		return normalizeMediaURL(x)
	case map[string]any:
		for _, k := range audioURLKeys {
			if u := normalizeMediaURL(mapStr(x, k)); u != "" {
				return u
			}
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := x[k].(string); ok {
				if u := normalizeMediaURL(s); u != "" {
					return u
				}
			}
		}
		for _, k := range keys {
			if _, isStr := x[k].(string); !isStr {
				if u := findFirstURLRecursive(x[k], depth+1); u != "" {
					return u
				}
			}
		}
	case []any:
		for _, item := range x {
			if u := findFirstURLRecursive(item, depth+1); u != "" {
				return u
			}
		}
	}
	return ""
}

func findAudioContainer(content map[string]any) map[string]any {
	if content == nil {
		return nil
	}
	for _, k := range []string{"audio", "voice", "audioContent", "sound", "audioInfo"} {
		if m := asMap(content[k]); m != nil {
			return m
		}
	}
	if m := asMap(content["media"]); m != nil {
		if findFirstURLRecursive(m, 0) != "" || m["duration"] != nil || m["audioDuration"] != nil {
			return m
		}
	}
	return nil
}

func hasAudioContent(content map[string]any) bool {
	if content == nil {
		return false
	}
	for _, k := range []string{"audio", "voice", "audioContent", "sound", "audioInfo"} {
		if content[k] != nil {
			return true
		}
	}
	for _, k := range []string{"audioUrl", "voiceUrl", "amrUrl"} {
		if normalizeMediaURL(mapStr(content, k)) != "" {
			return true
		}
	}
	for _, k := range []string{"url", "downloadUrl", "mediaUrl", "ossUrl", "playUrl", "src"} {
		if isLikelyAudioURL(mapStr(content, k)) {
			return true
		}
	}
	return false
}

func extractAudioPayload(content map[string]any, payload map[string]any) {
	if content == nil || payload == nil {
		return
	}
	audio := findAudioContainer(content)
	audioURL := findFirstURLRecursive(audio, 0)
	if audioURL == "" {
		for _, k := range audioURLKeys {
			if u := normalizeMediaURL(mapStr(content, k)); u != "" {
				audioURL = u
				break
			}
		}
	}
	if audioURL == "" {
		audioURL = findFirstURLRecursive(content, 0)
	}

	dur := asInt(firstNonNil(
		audio["duration"], audio["audioDuration"], audio["voiceDuration"], audio["durationMs"], audio["length"], audio["time"], audio["seconds"],
		content["duration"], content["audioDuration"], content["voiceDuration"], content["durationMs"], content["length"],
	))
	if dur > 600 {
		dur = (dur + 500) / 1000
		if dur < 1 {
			dur = 1
		}
	}
	asrText := strings.TrimSpace(firstNonEmpty(
		mapStr(audio, "recognition"),
		mapStr(audio, "asrText"),
		mapStr(audio, "transcript"),
		mapStr(audio, "text"),
		mapStr(audio, "translate"),
		mapStr(audio, "voiceText"),
		mapStr(content, "recognition"),
		mapStr(content, "asrText"),
		mapStr(content, "transcript"),
		mapStr(content, "text"),
		mapStr(content, "translate"),
		mapStr(content, "voiceText"),
	))
	if audioURL != "" {
		payload["audio_url"] = audioURL
		payload["urls"] = []string{audioURL}
	}
	if dur > 0 {
		payload["duration"] = dur
	}
	if asrText != "" {
		payload["transcript"] = asrText
	}
}

func parseNormalizedContent(content map[string]any, ct int, payload map[string]any) (msgType, text, orderNo, itemID string) {
	msgType = "unknown"
	if content == nil {
		return msgType, "", "", ""
	}
	switch ct {
	case CTText:
		msgType = "text"
		text = mapStr(asMap(content["text"]), "text")
	case CTImage:
		msgType = "image"
		extractImagePayload(content, payload)
		text = "[图片]"
	case CTAudio:
		msgType = "audio"
		extractAudioPayload(content, payload)
		text = "[语音]"
	case CTVideo:
		msgType = "video"
		vid := asMap(content["video"])
		var urls []string
		if u := normalizeMediaURL(mapStr(vid, "url")); u != "" {
			urls = append(urls, u)
		}
		payload["urls"] = urls
		payload["snapshot"] = normalizeMediaURL(mapStr(vid, "snapshot"))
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
		itemID = col.itemID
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
		if origin := mapStr(asMap(asMap(wd["originContent"])["text"]), "text"); origin != "" {
			payload["origin_text"] = origin
		}
	case CTEmptySystem:
		msgType = "tip"
		text = "[系统消息]"
	default:
		if hasAudioContent(content) {
			msgType = "audio"
			extractAudioPayload(content, payload)
			text = "[语音]"
		} else if content["image"] != nil {
			msgType = "image"
			extractImagePayload(content, payload)
			text = "[图片]"
		} else if summary := StripHTML(mapStr(asMap(content["lite"]), "summary")); summary != "" {
			msgType = "card"
			text = summary
		}
	}
	return msgType, text, orderNo, itemID
}

// NormalizedSession represents a Goofish IM conversation from IMPaas LWP or pc.session.sync v3.0.
type NormalizedSession struct {
	ConversationID       string     `json:"conversation_id"`
	Role                 string     `json:"role"` // seller | buyer | ""
	PeerID               string     `json:"peer_id"`
	PeerNick             string     `json:"peer_nick"`
	PeerAvatar           string     `json:"peer_avatar"`
	ItemID               string     `json:"item_id"`
	ItemTitle            string     `json:"item_title"`
	ItemImage            string     `json:"item_image"`
	LastMessage          string     `json:"last_message"`
	LastMessageAt        *time.Time `json:"last_message_at"`
	LastMessageDirection string     `json:"last_message_direction"`
	OrderNo              string     `json:"order_no"`
	Unread               int        `json:"unread"`
	Version              int64      `json:"version"`
	SortIndex            int64      `json:"sort_index"`
}

// NormalizedMessage represents a Goofish IM message from pc.message.sync v1.0.
type NormalizedMessage struct {
	ExternalID   string         `json:"external_id"`
	CandidateIDs []string       `json:"candidate_ids,omitempty"`
	Type         string         `json:"type"`
	ContentType  int            `json:"content_type"`
	Content      string         `json:"content"`
	Payload      map[string]any `json:"payload"`
	SenderID     string         `json:"sender_id"`
	SenderNick   string         `json:"sender_nick"`
	Direction    string         `json:"direction"` // in | out | system
	CreatedAt    *time.Time     `json:"created_at"`
	TimestampMS  int64          `json:"timestamp_ms"`
	Version      int64          `json:"version"`
	OrderNo      string         `json:"order_no"`
	ItemID       string         `json:"item_id"`
	SessionID    string         `json:"session_id"`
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
	ExternalID     string         `json:"external_id"`
	CandidateIDs   []string       `json:"candidate_ids,omitempty"`
	ConversationID string         `json:"conversation_id"`
	SenderID       string         `json:"sender_id"`
	Receivers      []string       `json:"receivers"`
	BuyerName      string         `json:"buyer_name"`
	ItemID         string         `json:"item_id"`
	Content        string         `json:"content"`
	MsgType        string         `json:"msg_type"`
	Payload        map[string]any `json:"payload,omitempty"`
	TimestampMS    int64          `json:"timestamp_ms,omitempty"`
	OrderID        string         `json:"order_id"`
	IsPaidEvent    bool           `json:"is_paid_event"`
	AmountCNY      *float64       `json:"amount_cny"`
	UnreadCount    *int           `json:"unread_count,omitempty"`
	HasReadStatus  bool           `json:"has_read_status,omitempty"`
}

// LiveWSStateEvent represents a non-message LWP WebSocket state push event
// such as peer read receipt (40103), message recall (40104), or self read/clearRedPoint (40004/40102).
type LiveWSStateEvent struct {
	Kind           string   `json:"kind"` // "peer_read" | "recall" | "self_read"
	ConversationID string   `json:"conversation_id"`
	MessageID      string   `json:"message_id,omitempty"`
	MessageIDs     []string `json:"message_ids,omitempty"`
	UnreadCount    int      `json:"unread_count,omitempty"`
	SenderUID      string   `json:"sender_uid,omitempty"`
	OperatorUID    string   `json:"operator_uid,omitempty"`
	OriginText     string   `json:"origin_text,omitempty"`
	CreateAtMS     int64    `json:"create_at_ms,omitempty"`
	EventTimeMS    int64    `json:"event_time_ms,omitempty"`
}

// normalizeIMMessageID normalizes a Goofish IM message ID:
// trims whitespace, strips any "@..." suffix, and rejects sentinel values ("", "0", "-1", "null", "nil").
func normalizeIMMessageID(v any) string {
	if v == nil {
		return ""
	}
	switch v.(type) {
	case map[string]any, []any, []string, bool:
		return ""
	}
	s := strings.TrimSpace(asString(v))
	if idx := strings.IndexByte(s, '@'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	switch strings.ToLower(s) {
	case "", "0", "-1", "null", "nil":
		return ""
	}
	return s
}

func collectCandidateIDs(vals ...any) []string {
	var out []string
	seen := make(map[string]bool, len(vals))
	for _, v := range vals {
		id := normalizeIMMessageID(v)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// stripGoofishDomain strips any "@goofish" (or "@...") JID suffix and trims whitespace.
func stripGoofishDomain(id string) string {
	s := strings.TrimSpace(id)
	if idx := strings.IndexByte(s, '@'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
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

	peerID := stripGoofishDomain(mapStr(peer, "userId"))
	if !isValidPeerID(peerID, "") || myIDs[peerID] {
		return nil
	}
	peerNick := firstNonEmpty(mapStr(peer, "fishNick"), mapStr(peer, "nick"))
	if !isValidPeerNick(peerNick) {
		peerNick = ""
	}

	return &NormalizedSession{
		ConversationID: sessionID,
		Role:           role,
		PeerID:         peerID,
		PeerNick:       peerNick,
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
	msgType, text, orderNo, itemID := parseNormalizedContent(content, ct, payload)
	if text == "" && msgType == "unknown" {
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
	if msgType == "text" || msgType == "image" || msgType == "video" || msgType == "audio" {
		if isMe {
			direction = "out"
		} else {
			direction = "in"
		}
	}

	if direction == "system" && msgType == "withdraw" {
		payload["recalled"] = true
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

// NormalizeIMPaasConversation normalizes one IMPaas LWP userConv entry into NormalizedSession.
func NormalizeIMPaasConversation(entry map[string]any, myUID string) *NormalizedSession {
	if entry == nil {
		return nil
	}
	uc := asMap(entry["singleChatUserConversation"])
	if uc == nil {
		uc = entry
	}
	sc := asMap(uc["singleChatConversation"])
	if sc == nil {
		sc = uc
	}
	cid := stripGoofishDomain(firstNonEmpty(mapStr(sc, "cid"), mapStr(uc, "cid")))
	if cid == "" {
		return nil
	}
	bizType := firstNonEmpty(mapStr(sc, "bizType"), mapStr(uc, "bizType"))
	if bizType == "3" {
		return nil
	}

	myClean := stripGoofishDomain(myUID)
	pairFirst := stripGoofishDomain(mapStr(sc, "pairFirst"))
	pairSecond := stripGoofishDomain(mapStr(sc, "pairSecond"))
	peerID := ""
	if myClean != "" {
		if pairFirst == myClean && pairSecond != "" {
			peerID = pairSecond
		} else if pairSecond == myClean && pairFirst != "" {
			peerID = pairFirst
		}
	}
	if peerID == "" {
		if pairFirst != "" && pairFirst != myClean {
			peerID = pairFirst
		} else if pairSecond != "" && pairSecond != myClean {
			peerID = pairSecond
		}
	}
	if !isValidPeerID(peerID, myClean) {
		return nil
	}

	lastMsgRaw := asMap(uc["lastMessage"])
	if lastMsgRaw == nil {
		lastMsgRaw = asMap(entry["lastMessage"])
	}
	if uc["visible"] != nil && !asBool(uc["visible"]) && lastMsgRaw == nil {
		return nil
	}

	ext := parseJSONMap(sc["extension"])
	if ext == nil {
		ext = parseJSONMap(uc["extension"])
	}
	itemID := firstNonEmpty(mapStr(ext, "itemId"), mapStr(ext, "item_id"))
	itemTitle := firstNonEmpty(mapStr(ext, "itemTitle"), mapStr(ext, "title"))
	itemImage := firstNonEmpty(mapStr(ext, "itemMainPic"), mapStr(ext, "itemPic"), mapStr(ext, "mainPic"))
	itemSeller := stripGoofishDomain(firstNonEmpty(mapStr(ext, "itemSellerId"), mapStr(ext, "ownerUserId"), mapStr(ext, "sellerId")))

	role := ""
	if itemSeller != "" && myClean != "" {
		if itemSeller == myClean {
			role = "seller"
		} else {
			role = "buyer"
		}
	}

	unread := asInt(uc["redPoint"])
	if unread < 0 {
		unread = 0
	}
	lastMS := asInt64(firstNonNil(uc["last_message_time"], uc["lastMessageTime"], uc["modifyTime"], sc["modifyTime"]))
	lastAt := MSToTime(lastMS)
	version := asInt64(asMap(uc["conversationVersion"])["convVersion"])
	if version == 0 {
		version = asInt64(asMap(sc["conversationVersion"])["convVersion"])
	}

	out := &NormalizedSession{
		ConversationID: cid,
		Role:           role,
		PeerID:         peerID,
		ItemID:         itemID,
		ItemTitle:      itemTitle,
		ItemImage:      itemImage,
		LastMessageAt:  lastAt,
		Unread:         unread,
		Version:        version,
		SortIndex:      lastMS,
	}

	if lastMsgRaw != nil {
		lastMsgNode := asMap(lastMsgRaw["message"])
		if lastMsgNode == nil {
			lastMsgNode = lastMsgRaw
		}
		lastExt := parseJSONMap(lastMsgNode["extension"])
		if lastSender := stripGoofishDomain(mapStr(lastExt, "senderUserId")); lastSender == peerID {
			if remTitle := mapStr(lastExt, "reminderTitle"); isValidPeerNick(remTitle) {
				out.PeerNick = remTitle
			}
		}
		if lm := NormalizeIMPaasMessage(lastMsgRaw, myClean); lm != nil {
			out.LastMessage = lm.Content
			out.LastMessageDirection = lm.Direction
			if out.PeerNick == "" && lm.SenderID == peerID && isValidPeerNick(lm.SenderNick) {
				out.PeerNick = lm.SenderNick
			}
			if lm.OrderNo != "" {
				out.OrderNo = lm.OrderNo
			}
			if out.ItemID == "" && lm.ItemID != "" {
				out.ItemID = lm.ItemID
			}
			if out.LastMessageAt == nil && lm.CreatedAt != nil {
				out.LastMessageAt = lm.CreatedAt
			}
			if out.SortIndex == 0 && lm.TimestampMS > 0 {
				out.SortIndex = lm.TimestampMS
			}
		}
	}
	return out
}

// NormalizeIMPaasMessage normalizes one IMPaas LWP userMessageModel into NormalizedMessage.
func NormalizeIMPaasMessage(rawUM map[string]any, myUID string) *NormalizedMessage {
	if rawUM == nil {
		return nil
	}
	msg := asMap(rawUM["message"])
	if msg == nil {
		msg = rawUM
	}
	ext := parseJSONMap(msg["extension"])
	extJSON := parseJSONMap(ext["extJson"])
	if mapStr(extJSON, "msgArg1") == "MsgTips" {
		return nil
	}

	cid := stripGoofishDomain(firstNonEmpty(mapStr(msg, "cid"), mapStr(rawUM, "cid")))
	senderID := stripGoofishDomain(firstNonEmpty(
		mapStr(asMap(msg["sender"]), "uid"),
		mapStr(ext, "senderUserId"),
		mapStr(msg, "senderId"),
		mapStr(msg, "senderUserId"),
	))
	myClean := stripGoofishDomain(myUID)
	isMe := myClean != "" && senderID != "" && senderID == myClean

	tsMS := asInt64(firstNonNil(msg["createAt"], rawUM["createAt"], msg["timeStamp"]))
	version := asInt64(asMap(rawUM["conversationVersion"])["convVersion"])
	if version == 0 {
		version = asInt64(asMap(msg["conversationVersion"])["convVersion"])
	}

	candidateIDs := collectCandidateIDs(
		msg["messageId"],
		rawUM["messageId"],
		extJSON["messageId"],
		msg["uuid"],
	)
	externalID := ""
	if len(candidateIDs) > 0 {
		externalID = candidateIDs[0]
	}
	if externalID == "" && cid != "" && tsMS > 0 {
		externalID = fmt.Sprintf("im-%s-%d", cid, tsMS)
	}
	if externalID == "" {
		return nil
	}

	msgStatus := asInt(firstNonNil(rawUM["msgStatus"], msg["msgStatus"], rawUM["4"]))
	readStatus := asInt(firstNonNil(rawUM["readStatus"], rawUM["2"]))
	payload := make(map[string]any)
	text := ""
	msgType := "unknown"
	ct := -1
	orderNo := ""
	itemID := ""

	if msgStatus == 2 {
		msgType = "withdraw"
		ct = CTWithdraw
		text = "[撤回了一条消息]"
		payload["recalled"] = true
		if senderID != "" {
			if isMe {
				payload["recalled_direction"] = "out"
			} else {
				payload["recalled_direction"] = "in"
			}
		}
		if rf := asMap(firstNonNil(rawUM["recallFeature"], msg["recallFeature"], rawUM["5"])); rf != nil {
			if opUID := stripGoofishDomain(firstNonEmpty(mapStr(rf, "operatorUid"), mapStr(rf, "4"))); opUID != "" {
				payload["recalled_by"] = opUID
			}
			if rfExt := parseJSONMap(firstNonNil(rf["extension"], rf["5"])); rfExt != nil {
				if originText := strings.TrimSpace(firstNonEmpty(mapStr(rfExt, "textContent"), mapStr(rfExt, "originText"))); originText != "" {
					payload["origin_text"] = originText
				}
			}
		}
		// If origin_text is still empty, check if msg["content"] still carries decodable text.
		if mapStr(payload, "origin_text") == "" {
			if rawContent := asMap(msg["content"]); rawContent != nil {
				eff := rawContent
				innerCT := asInt(rawContent["contentType"])
				if innerCT == 101 {
					if customData := asMap(rawContent["custom"])["data"]; customData != nil {
						if dec := decodeContentBlob(customData); len(dec) > 0 {
							if nested := asMap(dec["content"]); nested != nil {
								eff = nested
							} else {
								eff = dec
							}
							if eff["contentType"] != nil {
								innerCT = asInt(eff["contentType"])
							}
						}
					}
				}
				if innerCT == CTText {
					if orig := strings.TrimSpace(mapStr(asMap(eff["text"]), "text")); orig != "" {
						payload["origin_text"] = orig
					}
				}
			}
		}
	} else {
		content := asMap(msg["content"])
		if content != nil && content["contentType"] != nil {
			ct = asInt(content["contentType"])
		}
		effectiveContent := content
		if ct == 101 && content != nil {
			if customData := asMap(content["custom"])["data"]; customData != nil {
				if decoded := decodeContentBlob(customData); len(decoded) > 0 {
					if nested := asMap(decoded["content"]); nested != nil {
						effectiveContent = nested
					} else {
						effectiveContent = decoded
					}
					if effectiveContent["contentType"] != nil {
						ct = asInt(effectiveContent["contentType"])
					} else if effectiveContent["type"] != nil {
						if t := asInt(effectiveContent["type"]); t > 0 {
							ct = t
						}
					}
				}
			}
		}

		if effectiveContent != nil {
			msgType, text, orderNo, itemID = parseNormalizedContent(effectiveContent, ct, payload)

			if text == "" {
				if summary := StripHTML(mapStr(asMap(effectiveContent["lite"]), "summary")); summary != "" {
					text = summary
				}
			}
			walked := walkPayloadMetadata(effectiveContent)
			if orderNo == "" && walked.orderID != "" {
				orderNo = walked.orderID
			}
			if itemID == "" && walked.itemID != "" {
				itemID = walked.itemID
			}
			if text == "" && len(walked.texts) > 0 {
				text = walked.texts[0]
			}
		}

		if text == "" && content != nil {
			if customSummary := StripHTML(mapStr(asMap(content["custom"]), "summary")); customSummary != "" {
				text = customSummary
				if msgType == "unknown" {
					msgType = "card"
				}
			}
		}
		if text == "" {
			if rem := StripHTML(mapStr(ext, "reminderContent")); rem != "" {
				text = rem
				if msgType == "unknown" {
					msgType = "tip"
				}
			}
		}
		if text == "" && ct >= 0 {
			text = fmt.Sprintf("[暂不支持的消息类型 %d]", ct)
		}
	}

	urlItemID, urlOrderID := extractQueryIDs(mapStr(ext, "reminderUrl"))
	if orderNo == "" {
		orderNo = firstNonEmpty(
			mapStr(ext, "orderId"), mapStr(ext, "bizOrderId"),
			mapStr(extJSON, "orderId"), mapStr(extJSON, "bizOrderId"),
			urlOrderID,
		)
	}
	if itemID == "" {
		itemID = firstNonEmpty(
			mapStr(ext, "itemId"),
			mapStr(extJSON, "itemId"),
			urlItemID,
		)
	}
	if orderNo != "" {
		payload["order_no"] = orderNo
	}
	if itemID != "" {
		payload["item_id"] = itemID
	}

	direction := "system"
	if msgType == "text" || msgType == "image" || msgType == "video" || msgType == "audio" {
		if isMe {
			direction = "out"
		} else {
			direction = "in"
		}
	}

	if direction == "out" || direction == "in" {
		readSetting := asInt(firstNonNil(msg["msgReadStatusSetting"], msg["12"]))
		recvCnt := asInt(firstNonNil(msg["receiverCount"], msg["7"]))
		unreadRaw := firstNonNil(msg["unreadCount"], msg["8"])
		if direction == "out" && readSetting != 2 {
			if unreadRaw != nil {
				payload["peer_read"] = asInt(unreadRaw) <= 0
			} else if readSetting == 1 || recvCnt > 0 {
				payload["peer_read"] = true
			}
		} else if direction == "in" && readSetting != 2 {
			if readStatus == 2 {
				payload["self_read"] = true
			} else if rawUM["readStatus"] != nil || rawUM["2"] != nil || readSetting == 1 {
				payload["self_read"] = false
			}
		}
	}

	senderNick := firstNonEmpty(mapStr(ext, "reminderTitle"), mapStr(ext, "senderNick"))
	return &NormalizedMessage{
		ExternalID:   externalID,
		CandidateIDs: candidateIDs,
		Type:         msgType,
		ContentType:  ct,
		Content:      text,
		Payload:      payload,
		SenderID:     senderID,
		SenderNick:   senderNick,
		Direction:    direction,
		CreatedAt:    MSToTime(tsMS),
		TimestampMS:  tsMS,
		Version:      version,
		OrderNo:      orderNo,
		ItemID:       itemID,
		SessionID:    cid,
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
	if err := UnmarshalJSONPreserveInts([]byte(s), &out); err != nil {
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
	case json.Number:
		var err error
		f, err = x.Float64()
		if err != nil {
			return 0, false
		}
	case float64:
		f = x
	case int:
		f = float64(x)
	case int32:
		f = float64(x)
	case int64:
		f = float64(x)
	case uint32:
		f = float64(x)
	case uint64:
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
