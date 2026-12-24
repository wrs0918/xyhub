package xianyu

import (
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
		"我已成功小刀，待发货",
		"我已成功小刀,待发货",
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
		"我已小刀，待刀成",
		"我已小刀,待刀成",
		"待刀成",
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
		text = extractReadableSystemText(content)
		if text == "" {
			text = "[系统消息]"
		}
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

// IsOfficialSystemPeerID reports whether peerID belongs to Xianyu's official system/bot accounts
// (default: "0", "100" 系统消息, "1400" 闲小蜜) plus any extra IDs in comma-separated extraCSV.
// Referenced from chemmhi/FishAgent & Christ9038/Ydisks-Xianyu-Helper.
func IsOfficialSystemPeerID(peerID, extraCSV string) bool {
	pid := stripGoofishDomain(peerID)
	if pid == "" {
		return false
	}
	switch pid {
	case "0", "100", "1400":
		return true
	}
	if strings.TrimSpace(extraCSV) != "" {
		for _, part := range strings.Split(extraCSV, ",") {
			if p := stripGoofishDomain(part); p != "" && p == pid {
				return true
			}
		}
	}
	return false
}

// IsBargainPendingCard detects Stage 1 of Xianyu's two-stage bargain ("我已小刀，待刀成").
// Stage 1 must NEVER trigger card delivery; only free-shipping release when auto_freeship=true.
func IsBargainPendingCard(text string, payload map[string]any) bool {
	candidates := []string{text}
	if payload != nil {
		for _, k := range []string{"title", "desc", "summary"} {
			if s := mapStr(payload, k); s != "" {
				candidates = append(candidates, s)
			}
		}
	}
	for _, c := range candidates {
		t := strings.TrimSpace(c)
		if strings.Contains(t, "我已小刀，待刀成") || strings.Contains(t, "我已小刀,待刀成") {
			return true
		}
	}
	return false
}

// IsBargainSuccessCard detects Stage 2 of Xianyu's two-stage bargain ("我已成功小刀，待发货").
func IsBargainSuccessCard(text string, payload map[string]any) bool {
	candidates := []string{text}
	if payload != nil {
		for _, k := range []string{"title", "desc", "summary"} {
			if s := mapStr(payload, k); s != "" {
				candidates = append(candidates, s)
			}
		}
	}
	for _, c := range candidates {
		t := strings.TrimSpace(c)
		if strings.Contains(t, "我已成功小刀，待发货") || strings.Contains(t, "我已成功小刀,待发货") {
			return true
		}
	}
	return false
}

// IsBuyerRatedTip detects platform notification indicating the buyer completed rating.
func IsBuyerRatedTip(text string) bool {
	t := strings.TrimSpace(text)
	return strings.Contains(t, "对方完成了评价")
}

func extractReadableSystemText(content map[string]any) string {
	if content == nil {
		return ""
	}
	for _, k := range []string{"tip", "system", "notice", "lite"} {
		if m := asMap(content[k]); m != nil {
			if s := StripHTML(firstNonEmpty(mapStr(m, "text"), mapStr(m, "title"), mapStr(m, "content"), mapStr(m, "summary"))); s != "" {
				return s
			}
		} else if s := StripHTML(asString(content[k])); s != "" {
			return s
		}
	}
	if cust := asMap(content["custom"]); cust != nil {
		if rawData := mapStr(cust, "data"); rawData != "" {
			if decoded := decodePackageEntry(rawData); decoded != nil {
				for _, k := range []string{"title", "text", "content", "summary", "desc", "tipText"} {
					if s := StripHTML(mapStr(decoded, k)); s != "" {
						return s
					}
				}
			}
		}
	}
	return ""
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
