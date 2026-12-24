package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Dry-Run Playground & Live Incoming Auto-Reply Pipeline
// ---------------------------------------------------------------------------

// AICSTestInput is the dry-run request payload for POST /api/ai-cs/test.
type AICSTestInput struct {
	Message         string            `json:"message"`
	ItemTitle       string            `json:"item_title"`
	ItemPrice       float64           `json:"item_price"`
	MinProfitCNY    float64           `json:"min_profit_cny"`
	BargainEnabled  *bool             `json:"bargain_enabled"`
	UpstreamCostCNY float64           `json:"upstream_cost_cny"`
	ItemDescription string            `json:"item_description"`
	FAQGuide        string            `json:"faq_guide,omitempty"`
	InStock         *bool             `json:"in_stock"`
	History         []AICSHistoryTurn `json:"history"`
}

// AICSTestResult is the structured response for POST /api/ai-cs/test.
type AICSTestResult struct {
	Reply               string   `json:"reply"`
	Intent              string   `json:"intent"`
	FloorPrice          float64  `json:"floor_price"`
	TriggeredGuardrail  bool     `json:"triggered_guardrail"`
	GuardrailReason     string   `json:"guardrail_reason,omitempty"`
	BuyerOffer          *float64 `json:"buyer_offer,omitempty"`
	BargainingAllowed   bool     `json:"bargaining_allowed"`
	ComplianceSanitized bool     `json:"compliance_sanitized"`
	LLMUsed             bool     `json:"llm_used"`
	Notice              string   `json:"notice,omitempty"`
}

// RunAICSTest executes the AI CS dry-run pipeline (intent + floor + prompt + LLM/fallback + floor post-check + compliance sanitizer).
func RunAICSTest(ctx context.Context, store *db.Store, cfg AICSConfig, in AICSTestInput) (*AICSTestResult, error) {
	msg := strings.TrimSpace(in.Message)
	if msg == "" {
		return nil, fmt.Errorf("测试消息不能为空")
	}

	bargain := cfg.BargainEnabled
	if in.BargainEnabled != nil {
		bargain = *in.BargainEnabled
	}
	inStock := true
	if in.InStock != nil {
		inStock = *in.InStock
	}

	intent, buyerOffer, _ := ClassifyBuyerIntent(msg)
	floorPrice, bargainingAllowed := ComputeBargainingFloor(in.ItemPrice, bargain, in.UpstreamCostCNY, in.MinProfitCNY)
	floorPrice, bargainingAllowed = HoldFirstBargain(intent, in.History, in.ItemPrice, floorPrice, bargainingAllowed)

	pub := AICSPublicItemContext{
		ItemTitle:         strings.TrimSpace(in.ItemTitle),
		ItemPriceCNY:      in.ItemPrice,
		InStock:           inStock,
		PublicDescription: strings.TrimSpace(in.ItemDescription),
		FAQGuide:          strings.TrimSpace(in.FAQGuide),
	}

	promptMsgs := BuildAICSMessages(cfg, pub, in.History, msg, intent, buyerOffer, floorPrice, bargainingAllowed)

	var rawReply string
	llmUsed := false
	notice := ""

	aiCfg := cfg.ToAIConfig()
	if aiCfg.IsConfigured() {
		callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		out, err := CallChatCompletion(callCtx, aiCfg, promptMsgs, 0.3, 300, false)
		if err != nil {
			return nil, err
		}
		rawReply = out
		llmUsed = true
	} else {
		rawReply = localFallbackCSReply(intent, pub, floorPrice, bargainingAllowed, buyerOffer)
		notice = "未配置 AI_BASE_URL / AI_API_KEY / AI_MODEL，当前展示本地智能规则与议价防线预览"
	}

	guarded, triggered, reason := EnforceBargainingFloorGuardrail(rawReply, floorPrice, in.ItemPrice, bargainingAllowed, intent, buyerOffer)
	sanitized, compMod := SanitizeAICompliance(ctx, store, guarded)
	// Re-verify floor invariant after compliance text replacement.
	sanitized, triggered2, reason2 := EnforceBargainingFloorGuardrail(sanitized, floorPrice, in.ItemPrice, bargainingAllowed, intent, buyerOffer)
	if triggered2 && !triggered {
		triggered = true
		reason = reason2
	}

	return &AICSTestResult{
		Reply:               sanitized,
		Intent:              intent,
		FloorPrice:          floorPrice,
		TriggeredGuardrail:  triggered,
		GuardrailReason:     reason,
		BuyerOffer:          buyerOffer,
		BargainingAllowed:   bargainingAllowed,
		ComplianceSanitized: compMod,
		LLMUsed:             llmUsed,
		Notice:              notice,
	}, nil
}

func localFallbackCSReply(intent string, pub AICSPublicItemContext, floorPrice float64, bargainingAllowed bool, buyerOffer *float64) string {
	switch intent {
	case IntentHumanHandover:
		return "好的亲，已为您通知人工客服，店主看到消息后会第一时间在站内回复您，请稍候～"
	case IntentRefundDispute:
		return "亲您先别着急，已为您通知店主人工核实处理，请把遇到的具体问题发在站内聊天，我们会尽快为您解决～"
	case IntentBulkOrder:
		return "亲您好，批量采购需求已通知店主，店主上线后会在站内与您确认库存与合作方案，请稍候～"
	case IntentBargain:
		if bargainingAllowed && buyerOffer != nil && floorPrice > 0 && *buyerOffer >= floorPrice && (pub.ItemPriceCNY <= 0 || *buyerOffer < pub.ItemPriceCNY) {
			return fmt.Sprintf("亲，诚心要的话可以按 ¥%.2f 给您，您直接拍下后联系我改价即可～", math.Max(*buyerOffer, floorPrice))
		}
		return SafeFloorReplyTemplate(floorPrice, pub.ItemPriceCNY, bargainingAllowed)
	case IntentAvailability:
		if !pub.InStock {
			return "亲您好，这款目前暂时缺货补货中哦，您可以先收藏关注，补货后第一时间上架～"
		}
		if pub.ItemPriceCNY > 0 {
			return fmt.Sprintf("亲在的，当前有货哦，标价 ¥%.2f，直接拍下即可站内快速交付～", pub.ItemPriceCNY)
		}
		return "亲在的，当前有货哦，直接拍下即可站内快速交付～"
	default:
		if !pub.InStock {
			return "亲您好，这款暂时缺货中，有任何疑问可以留言，店主看到后会及时回复您～"
		}
		if pub.ItemTitle != "" && pub.ItemPriceCNY > 0 {
			return fmt.Sprintf("亲您好，「%s」当前有货（标价 ¥%.2f），符合商品详情说明即可直接拍下，站内快速交付～", truncateRunes(pub.ItemTitle, 30), pub.ItemPriceCNY)
		}
		return "亲您好，商品在售有货，有需要可以直接拍下，站内快速为您交付～"
	}
}

// MatchedReplyRule holds the winning reply_rules entry and its behavioral flags.
type MatchedReplyRule struct {
	ID            int64
	RuleType      string
	ReplyText     string
	ReplyOnce     bool
	HandoffNotify bool
}

func ruleMatchesItemScope(ruleItemID, itemIDsJSON, targetItemID string) bool {
	target := strings.TrimSpace(targetItemID)
	primary := strings.TrimSpace(ruleItemID)
	var extra []string
	if raw := strings.TrimSpace(itemIDsJSON); raw != "" && raw != "[]" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	if primary == "" && len(extra) == 0 {
		return true
	}
	if target == "" {
		return false
	}
	if primary != "" && primary == target {
		return true
	}
	for _, id := range extra {
		if strings.TrimSpace(id) == target {
			return true
		}
	}
	return false
}

// MatchKeywordReplyRule evaluates deterministic exact/contains/regex reply_rules for an incoming buyer message.
func MatchKeywordReplyRule(ctx context.Context, store *db.Store, accountDBID int64, itemID, content string) string {
	m := MatchReplyRuleDetail(ctx, store, accountDBID, "", itemID, "keyword", content)
	if m == nil {
		return ""
	}
	return m.ReplyText
}

// MatchReplyRuleDetail evaluates reply_rules of the given ruleType ("keyword", "first_consult", or "default_fallback"),
// supporting multi-item scope (item_ids_json), reply_once atomic claims, and handoff_notify flags.
func MatchReplyRuleDetail(ctx context.Context, store *db.Store, accountDBID int64, convID, itemID, wantRuleType, content string) *MatchedReplyRule {
	if store == nil || store.DB == nil {
		return nil
	}
	if err := db.EnsureP3Migrations(ctx, store.DB); err != nil {
		slog.Warn("MatchReplyRuleDetail ensure p3 migrations failed", "err", err)
	}
	wantType := strings.ToLower(strings.TrimSpace(wantRuleType))
	if wantType == "" {
		wantType = "keyword"
	}
	text := strings.TrimSpace(content)
	if wantType == "keyword" && text == "" {
		return nil
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, item_id, COALESCE(item_ids_json, '[]'), COALESCE(rule_type, 'keyword'),
		       keyword, match_type, reply_text, COALESCE(reply_once, 0), COALESCE(handoff_notify, 0)
		FROM reply_rules
		WHERE enabled = 1 AND (account_id IS NULL OR account_id = ?)
		ORDER BY id ASC
	`, accountDBID)
	if err != nil {
		return nil
	}
	type ruleRow struct {
		id            int64
		itemID        string
		itemIDsJSON   string
		ruleType      string
		kw            string
		matchType     string
		replyText     string
		replyOnce     int
		handoffNotify int
	}
	var rules []ruleRow
	for rows.Next() {
		var r ruleRow
		if rows.Scan(&r.id, &r.itemID, &r.itemIDsJSON, &r.ruleType, &r.kw, &r.matchType, &r.replyText, &r.replyOnce, &r.handoffNotify) == nil {
			rules = append(rules, r)
		}
	}
	_ = rows.Close()

	lowerText := strings.ToLower(text)
	for _, r := range rules {
		rt := strings.ToLower(strings.TrimSpace(r.ruleType))
		if rt == "" {
			rt = "keyword"
		}
		if rt != wantType {
			continue
		}
		if !ruleMatchesItemScope(r.itemID, r.itemIDsJSON, itemID) {
			continue
		}
		if strings.TrimSpace(r.replyText) == "" {
			continue
		}
		matched := false
		if wantType == "first_consult" || wantType == "default_fallback" {
			matched = true
		} else {
			k := strings.TrimSpace(r.kw)
			if k == "" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(r.matchType)) {
			case "exact":
				matched = strings.EqualFold(text, k)
			case "regex":
				if re, rErr := compileCachedKeywordRegex(k); rErr == nil {
					matched = re.MatchString(text)
				}
			default:
				matched = strings.Contains(lowerText, strings.ToLower(k))
			}
		}
		if !matched {
			continue
		}
		if r.replyOnce != 0 && convID != "" {
			rk := fmt.Sprintf("reply_once:%d:%d:%s", r.id, accountDBID, stripGoofishDomain(convID))
			claimed, cErr := store.ClaimAutomationRun(ctx, db.AutomationRun{
				RunKey:    rk,
				TaskType:  "keyword_once",
				AccountID: accountDBID,
				TargetID:  stripGoofishDomain(convID),
				Status:    "success",
				Message:   fmt.Sprintf("命中仅回复一次规则 #%d", r.id),
			})
			if cErr != nil || !claimed {
				continue
			}
		}
		return &MatchedReplyRule{
			ID:            r.id,
			RuleType:      rt,
			ReplyText:     r.replyText,
			ReplyOnce:     r.replyOnce != 0,
			HandoffNotify: r.handoffNotify != 0,
		}
	}
	return nil
}

func compileCachedKeywordRegex(pattern string) (*regexp.Regexp, error) {
	if cached, ok := keywordRegexCache.Load(pattern); ok {
		return cached.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	if keywordRegexCacheCount.Load() >= maxKeywordRegexCacheEntries {
		keywordRegexCache.Range(func(k, _ any) bool {
			keywordRegexCache.Delete(k)
			return true
		})
		keywordRegexCacheCount.Store(0)
	}
	if _, loaded := keywordRegexCache.LoadOrStore(pattern, re); !loaded {
		keywordRegexCacheCount.Add(1)
	}
	return re, nil
}

// ShouldProcessIncomingMessage enforces pipeline step (a):
// ignores seller's own messages, system tips, empty messages, media placeholders without ASR, and fulfillment/order cards.
func ShouldProcessIncomingMessage(direction, msgType, content, senderID, myUID string, isPaidEvent bool) bool {
	if isPaidEvent {
		return false
	}
	if strings.ToLower(strings.TrimSpace(direction)) != "in" {
		return false
	}
	cleanSender := stripGoofishDomain(senderID)
	if IsOfficialSystemPeerID(cleanSender, "") {
		return false
	}
	cleanMe := stripGoofishDomain(myUID)
	if cleanMe != "" && cleanSender != "" && cleanSender == cleanMe {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(msgType)) {
	case "text", "audio":
	default:
		return false
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || isMediaPlaceholder(trimmed) {
		return false
	}
	switch trimmed {
	case "[卡片消息]", "[系统消息]", "[系统通知]", "[撤回了一条消息]":
		return false
	}
	if detectPaidEvent(trimmed) {
		return false
	}
	return true
}

// IncomingAutoReplyRequest describes an incoming live chat message to evaluate through the auto-reply pipeline.
type IncomingAutoReplyRequest struct {
	AccountDBID       int64
	MessageDBID       int64
	MyUID             string
	SellerNickname    string
	ConversationID    string
	PeerID            string
	BuyerNick         string
	ItemID            string
	Direction         string
	MsgType           string
	Content           string
	Payload           map[string]any
	IsPaidEvent       bool
	FallbackAI        AIConfig
	SendTextFn        func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error)
	NotifyFn          func(ctx context.Context, event, title, markdown string)
	TranscribeAudioFn func(ctx context.Context, store *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error)
	AnalyzeImageFn    func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error)
	NowUTC            time.Time
}

// AutoReplyOutcome reports what action ProcessIncomingAutoReply took.
type AutoReplyOutcome struct {
	Replied            bool
	Source             string // "keyword" | "ai_cs" | ""
	ReplyText          string
	SkippedReason      string
	Intent             string
	FloorPrice         float64
	TriggeredGuardrail bool
}

// ProcessIncomingAutoReply executes the strict 4-stage buyer auto-reply pipeline:
//
//	(a) Filter out seller messages, system tips, empty/placeholder messages, and order/fulfillment cards.
//	(b) Check Human Takeover Pause (chat_conversations.ai_paused_until > now) -> skip completely if paused.
//	(c) Check per-conversation rate limit / loop guard.
//	(d) Match deterministic keyword rules first; if none match and ai_cs_enabled && ai_enabled, invoke AI Smart CS
//	    with strict secret non-leakage, bargaining floor guardrails, compliance sanitization, and async seller alerts.
func ProcessIncomingAutoReply(ctx context.Context, store *db.Store, req IncomingAutoReplyRequest) AutoReplyOutcome {
	nowUTC := req.NowUTC
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}

	if req.IsPaidEvent || strings.ToLower(strings.TrimSpace(req.Direction)) != "in" {
		return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
	}
	cleanSender := stripGoofishDomain(req.PeerID)
	extraSysIDs := ""
	if store != nil && store.DB != nil {
		if raw, found, _ := store.GetSetting(ctx, "xianyu_system_user_ids", ""); found {
			extraSysIDs = raw
		}
	}
	if IsOfficialSystemPeerID(cleanSender, extraSysIDs) {
		return AutoReplyOutcome{SkippedReason: "official_system_user"}
	}
	cleanMe := stripGoofishDomain(req.MyUID)
	if cleanMe != "" && cleanSender != "" && cleanSender == cleanMe {
		return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
	}

	msgType := strings.ToLower(strings.TrimSpace(req.MsgType))
	effContent := strings.TrimSpace(req.Content)
	if msgType == "audio" && (effContent == "" || isMediaPlaceholder(effContent)) && req.Payload != nil {
		if tr := strings.TrimSpace(mapStr(req.Payload, "transcript")); tr != "" {
			effContent = tr
		}
	}

	cid := stripGoofishDomain(req.ConversationID)
	var alreadyPaused bool
	var preloadedCfg *AICSConfig
	multimodalFallback := ""

	switch msgType {
	case "text":
		if !ShouldProcessIncomingMessage(req.Direction, req.MsgType, effContent, req.PeerID, req.MyUID, req.IsPaidEvent) {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
	case "audio":
		if effContent != "" && !isMediaPlaceholder(effContent) {
			if !ShouldProcessIncomingMessage(req.Direction, req.MsgType, effContent, req.PeerID, req.MyUID, req.IsPaidEvent) {
				return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
			}
			break
		}
		if req.SendTextFn == nil && req.NotifyFn == nil {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		audioURL := ExtractAudioURLFromPayload(req.Payload)
		if audioURL == "" {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		if cid == "" {
			return AutoReplyOutcome{SkippedReason: "empty_conversation_id"}
		}
		alreadyPaused, _ = IsConversationAIPaused(ctx, store, req.AccountDBID, cid, nowUTC)
		if alreadyPaused {
			return AutoReplyOutcome{SkippedReason: "human_takeover_paused"}
		}
		cfg := LoadAICSConfig(ctx, store, req.FallbackAI)
		preloadedCfg = &cfg

		transcribed := ""
		if !alreadyPaused && req.SendTextFn != nil {
			if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
				return AutoReplyOutcome{SkippedReason: "rate_limited"}
			}
			if ok, reason := CanSpendAutoReplyBudget(req.AccountDBID, cid, nowUTC, cfg); !ok {
				buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
				dispatchMultimodalAlert(req, cid, "buyer_voice_alert", "买家发送了语音消息（待查看）",
					fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**说明**：收到未附带平台文字转写的语音消息，请及时查看处理。", buyerLabel, cid))
				return AutoReplyOutcome{SkippedReason: reason}
			}
			transcribeFn := req.TranscribeAudioFn
			if transcribeFn == nil {
				transcribeFn = TranscribeChatAudio
			}
			tr, tErr := transcribeFn(ctx, store, cfg.ToAIConfig(), req.Payload)
			if tErr == nil && strings.TrimSpace(tr) != "" {
				transcribed = strings.TrimSpace(tr)
			}
		}
		if transcribed != "" {
			effContent = transcribed
			persistAudioTranscriptToDB(ctx, store, req.AccountDBID, cid, req.MessageDBID, transcribed)
			if !ShouldProcessIncomingMessage(req.Direction, "text", effContent, req.PeerID, req.MyUID, req.IsPaidEvent) {
				return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
			}
		} else {
			buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
			dispatchMultimodalAlert(req, cid, "buyer_voice_alert", "买家发送了语音消息（待查看）",
				fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**说明**：收到未附带平台文字转写的语音消息，请及时查看处理。", buyerLabel, cid))
			return sendMultimodalHoldingReply(ctx, store, req, cid, cfg, alreadyPaused, false,
				"亲您好，已收到您的语音消息，暂时未能自动识别语音内容，方便的话请发文字说明，或稍等人工客服上线为您回复～", nowUTC)
		}
	case "image":
		if detectPaidEvent(effContent) {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		if req.SendTextFn == nil && req.NotifyFn == nil {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		if cid == "" {
			return AutoReplyOutcome{SkippedReason: "empty_conversation_id"}
		}
		alreadyPaused, _ = IsConversationAIPaused(ctx, store, req.AccountDBID, cid, nowUTC)
		if alreadyPaused {
			return AutoReplyOutcome{SkippedReason: "human_takeover_paused"}
		}
		cfg := LoadAICSConfig(ctx, store, req.FallbackAI)
		preloadedCfg = &cfg
		urls := ExtractImageURLsFromPayload(req.Payload)
		visionDesc := ""
		if !alreadyPaused && req.SendTextFn != nil && cfg.AIEnabled && cfg.AICSEnabled && cfg.ToAIConfig().IsConfigured() && len(urls) > 0 {
			if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
				return AutoReplyOutcome{SkippedReason: "rate_limited"}
			}
			if ok, reason := CanSpendAutoReplyBudget(req.AccountDBID, cid, nowUTC, cfg); !ok {
				buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
				detail := fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：买家发送了图片消息，请及时核实处理。", buyerLabel, cid)
				if len(urls) > 0 {
					detail += fmt.Sprintf("\n**图片链接**：%s", urls[0])
				}
				dispatchMultimodalAlert(req, cid, "buyer_media_alert", "买家发送了图片消息", detail)
				return AutoReplyOutcome{SkippedReason: reason}
			}
			analyzeFn := req.AnalyzeImageFn
			if analyzeFn == nil {
				analyzeFn = func(c context.Context, ac AIConfig, u, h string) (string, error) {
					return AnalyzeImageWithVision(c, ac, u, h, nil)
				}
			}
			if desc, vErr := analyzeFn(ctx, cfg.ToAIConfig(), urls[0], effContent); vErr == nil && strings.TrimSpace(desc) != "" {
				visionDesc = strings.TrimSpace(desc)
			}
		}
		if visionDesc != "" {
			effContent = "[买家发送了图片] 图片内容识别：" + visionDesc
			multimodalFallback = "image"
		} else {
			buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
			detail := fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：买家发送了图片消息，请及时核实处理。", buyerLabel, cid)
			if len(urls) > 0 {
				detail += fmt.Sprintf("\n**图片链接**：%s", urls[0])
			}
			dispatchMultimodalAlert(req, cid, "buyer_media_alert", "买家发送了图片消息", detail)
			return sendMultimodalHoldingReply(ctx, store, req, cid, cfg, alreadyPaused, false,
				"亲您好，已收到您发送的图片，已通知人工客服为您核实处理，请稍候～", nowUTC)
		}
	case "video":
		if detectPaidEvent(effContent) {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		if req.SendTextFn == nil && req.NotifyFn == nil {
			return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
		}
		if cid == "" {
			return AutoReplyOutcome{SkippedReason: "empty_conversation_id"}
		}
		alreadyPaused, _ = IsConversationAIPaused(ctx, store, req.AccountDBID, cid, nowUTC)
		if alreadyPaused {
			return AutoReplyOutcome{SkippedReason: "human_takeover_paused"}
		}
		cfg := LoadAICSConfig(ctx, store, req.FallbackAI)
		preloadedCfg = &cfg
		videoURL, snapshotURL := ExtractVideoInfoFromPayload(req.Payload)
		buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
		detail := fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：买家发送了视频消息，请及时查看处理。", buyerLabel, cid)
		if videoURL != "" {
			detail += fmt.Sprintf("\n**视频链接**：%s", videoURL)
		}
		dispatchMultimodalAlert(req, cid, "buyer_media_alert", "买家发送了视频消息", detail)

		visionDesc := ""
		if snapshotURL != "" && !alreadyPaused && req.SendTextFn != nil && cfg.AIEnabled && cfg.AICSEnabled && cfg.ToAIConfig().IsConfigured() {
			if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
				return AutoReplyOutcome{SkippedReason: "rate_limited"}
			}
			if ok, reason := CanSpendAutoReplyBudget(req.AccountDBID, cid, nowUTC, cfg); !ok {
				return AutoReplyOutcome{SkippedReason: reason}
			}
			analyzeFn := req.AnalyzeImageFn
			if analyzeFn == nil {
				analyzeFn = func(c context.Context, ac AIConfig, u, h string) (string, error) {
					return AnalyzeImageWithVision(c, ac, u, h, nil)
				}
			}
			if desc, vErr := analyzeFn(ctx, cfg.ToAIConfig(), snapshotURL, effContent); vErr == nil && strings.TrimSpace(desc) != "" {
				visionDesc = strings.TrimSpace(desc)
			}
		}
		if visionDesc != "" {
			effContent = "[买家发送了视频] 视频封面识别：" + visionDesc
			multimodalFallback = "video"
		} else {
			return sendMultimodalHoldingReply(ctx, store, req, cid, cfg, alreadyPaused, false,
				"亲您好，已收到您发送的视频消息，已通知人工客服尽快为您查看处理，请稍候～", nowUTC)
		}
	default:
		return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
	}

	if cid == "" {
		return AutoReplyOutcome{SkippedReason: "empty_conversation_id"}
	}

	// Classify buyer intent & dispatch urgent seller notifications asynchronously even if AI CS isn't replying,
	// or right before replying (human handover / refund dispute / bulk order).
	intent, buyerOffer, bulkQty := ClassifyBuyerIntent(effContent)
	maybeTriggerSellerAlert(req, cid, effContent, intent, bulkQty)

	if preloadedCfg == nil {
		alreadyPaused, _ = IsConversationAIPaused(ctx, store, req.AccountDBID, cid, nowUTC)
	}
	if intent == IntentHumanHandover || intent == IntentRefundDispute {
		if _, pErr := PauseConversationForEscalation(ctx, store, req.AccountDBID, cid, req.PeerID, req.BuyerNick, req.ItemID, nowUTC); pErr != nil {
			slog.Warn("pause conversation for escalation failed", "account_id", req.AccountDBID, "conversation_id", cid, "intent", intent, "err", pErr)
		}
	}

	// (b) Check Human Takeover Pause: if already paused before this turn, skip auto-reply completely!
	if alreadyPaused {
		return AutoReplyOutcome{SkippedReason: "human_takeover_paused", Intent: intent}
	}

	if req.SendTextFn == nil {
		return AutoReplyOutcome{SkippedReason: "no_sender", Intent: intent}
	}

	var cfg AICSConfig
	if preloadedCfg != nil {
		cfg = *preloadedCfg
	} else {
		cfg = LoadAICSConfig(ctx, store, req.FallbackAI)
	}

	// (c) Per-conversation rate limit / loop guard.
	if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
		return AutoReplyOutcome{SkippedReason: "rate_limited", Intent: intent}
	}

	// (d0) Item-scoped / global first-consult welcome reply (at most once per conversation + item).
	replyText := ""
	replySource := ""
	var floorPrice float64
	var triggeredGuardrail bool
	budgetReserved := false

	if fcRule := MatchReplyRuleDetail(ctx, store, req.AccountDBID, cid, req.ItemID, "first_consult", effContent); fcRule != nil {
		priorInbound := 0
		_ = store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM messages
			WHERE account_id = ? AND conversation_id = ? AND LOWER(direction) = 'in'
		`, req.AccountDBID, cid).Scan(&priorInbound)
		if priorInbound <= 1 {
			fcKey := fmt.Sprintf("first_consult:%d:%s:%s", req.AccountDBID, cid, firstNonEmpty(strings.TrimSpace(req.ItemID), "all"))
			if claimed, cErr := store.ClaimAutomationRun(ctx, db.AutomationRun{
				RunKey:    fcKey,
				TaskType:  "first_reply",
				AccountID: req.AccountDBID,
				TargetID:  cid,
				Status:    "success",
				Message:   "首次咨询自动发送预设欢迎语",
			}); cErr == nil && claimed {
				replyText = strings.TrimSpace(fcRule.ReplyText)
				replySource = "first_consult"
			}
		}
	}

	// (d1) Fast deterministic keyword auto-reply rules first.
	if strings.TrimSpace(replyText) == "" {
		if kwRule := MatchReplyRuleDetail(ctx, store, req.AccountDBID, cid, req.ItemID, "keyword", effContent); kwRule != nil && strings.TrimSpace(kwRule.ReplyText) != "" {
			if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
				return AutoReplyOutcome{SkippedReason: reason, Intent: intent}
			}
			budgetReserved = true
			replyText = strings.TrimSpace(kwRule.ReplyText)
			replySource = "keyword"
			if kwRule.HandoffNotify {
				if _, pErr := PauseConversationForEscalation(ctx, store, req.AccountDBID, cid, req.PeerID, req.BuyerNick, req.ItemID, nowUTC); pErr != nil {
					slog.Warn("handoff_notify pause failed", "account_id", req.AccountDBID, "conversation_id", cid, "err", pErr)
				}
				if req.NotifyFn != nil {
					buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
					req.NotifyFn(ctx, "human_handover", "关键词规则触发转人工",
						fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：%s", buyerLabel, cid, truncateRunes(effContent, 160)))
				}
			}
		}
	}

	// (d1.5) Optional External Agent / Dify / FastGPT delegation before built-in AI.
	if strings.TrimSpace(replyText) == "" {
		extCfg := LoadExtAgentConfig(ctx, store)
		if extCfg.Enabled && strings.TrimSpace(extCfg.BaseURL) != "" {
			pub, _, _, _, _ := LoadAICSContextFromDB(ctx, store, req.AccountDBID, cid, req.ItemID, false)
			orderStage := ""
			if extCfg.PassOrderStage {
				_ = store.Reader().QueryRowContext(ctx, `
					SELECT COALESCE(status, '') FROM orders
					WHERE account_id = ? AND (conversation_id = ? OR buyer_id = ?)
					ORDER BY id DESC LIMIT 1
				`, req.AccountDBID, cid, req.PeerID).Scan(&orderStage)
			}
			agStart := time.Now()
			agRes, agErr := CallExternalAgent(ctx, extCfg, ExtAgentRequest{
				AccountDBID:    req.AccountDBID,
				ConversationID: cid,
				BuyerID:        req.PeerID,
				BuyerNick:      req.BuyerNick,
				ItemID:         req.ItemID,
				ItemTitle:      pub.ItemTitle,
				ItemPriceCNY:   pub.ItemPriceCNY,
				OrderStage:     orderStage,
				Text:           effContent,
			})
			agDur := time.Since(agStart).Milliseconds()
			if agErr != nil {
				slog.Warn("external agent call failed, falling back to built-in AI", "err", agErr)
				_ = store.RecordAutomationRun(ctx, db.AutomationRun{
					TaskType:   "agent_reply",
					AccountID:  req.AccountDBID,
					TargetID:   cid,
					Status:     "failed",
					Message:    agErr.Error(),
					DurationMs: agDur,
				})
			} else if agRes.Handled && strings.TrimSpace(agRes.ReplyText) != "" {
				safe := sanitizeExternalAgentReply(ctx, store, agRes.ReplyText)
				if safe != "" {
					if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
						return AutoReplyOutcome{SkippedReason: reason, Intent: intent}
					}
					budgetReserved = true
					replyText = safe
					replySource = "ext_agent"
					_ = store.RecordAutomationRun(ctx, db.AutomationRun{
						TaskType:   "agent_reply",
						AccountID:  req.AccountDBID,
						TargetID:   cid,
						Status:     "success",
						Message:    fmt.Sprintf("已由外部 Agent (%s) 生成回复", extCfg.Protocol),
						DurationMs: agDur,
					})
				} else {
					_ = store.RecordAutomationRun(ctx, db.AutomationRun{
						TaskType:   "agent_reply",
						AccountID:  req.AccountDBID,
						TargetID:   cid,
						Status:     "failed",
						Message:    "外部 Agent 回复未通过合规校验，已拦截",
						DurationMs: agDur,
					})
				}
			}
		}
	}

	if strings.TrimSpace(replyText) == "" && cfg.AIEnabled && cfg.AICSEnabled {
		// (d2) Invoke Context-Aware AI Smart Customer Service.
		pub, history, floor, bargainingAllowed, redactions := LoadAICSContextFromDB(
			ctx, store, req.AccountDBID, cid, req.ItemID, cfg.BargainEnabled,
		)
		floorPrice = floor

		// Strip trailing history entry if it equals the just-inserted incoming message so we don't duplicate it.
		if len(history) > 0 && history[len(history)-1].Role == "user" && strings.TrimSpace(history[len(history)-1].Content) == effContent {
			history = history[:len(history)-1]
		}

		floor, bargainingAllowed = HoldFirstBargain(intent, history, pub.ItemPriceCNY, floor, bargainingAllowed)
		floorPrice = floor

		if intent == IntentHumanHandover || intent == IntentRefundDispute {
			if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
				return AutoReplyOutcome{SkippedReason: reason, Intent: intent, FloorPrice: floor}
			}
			budgetReserved = true
			replyText = localFallbackCSReply(intent, pub, floor, bargainingAllowed, buyerOffer)
			replySource = "ai_cs"
		} else if cfg.ToAIConfig().IsConfigured() {
			// Pre-deduct daily/consecutive/per-min budget BEFORE calling paid LLM API.
			if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
				return AutoReplyOutcome{SkippedReason: reason, Intent: intent, FloorPrice: floor}
			}
			budgetReserved = true
			promptMsgs := BuildAICSMessages(cfg, pub, history, effContent, intent, buyerOffer, floor, bargainingAllowed, redactions...)
			select {
			case aiCSSem <- struct{}{}:
				callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				llmOut, err := CallChatCompletion(callCtx, cfg.ToAIConfig(), promptMsgs, 0.3, 280, false)
				cancel()
				<-aiCSSem
				if err == nil && strings.TrimSpace(llmOut) != "" {
					guarded, trig, _ := EnforceBargainingFloorGuardrail(llmOut, floor, pub.ItemPriceCNY, bargainingAllowed, intent, buyerOffer)
					sanitized, _ := SanitizeAICompliance(ctx, store, guarded)
					sanitized, trig2, _ := EnforceBargainingFloorGuardrail(sanitized, floor, pub.ItemPriceCNY, bargainingAllowed, intent, buyerOffer)
					replyText = sanitized
					triggeredGuardrail = trig || trig2
					replySource = "ai_cs"
				}
			default:
				return AutoReplyOutcome{SkippedReason: "ai_cs_busy", Intent: intent, FloorPrice: floor}
			}
		}
	}

	if strings.TrimSpace(replyText) == "" {
		if dfRule := MatchReplyRuleDetail(ctx, store, req.AccountDBID, cid, req.ItemID, "default_fallback", effContent); dfRule != nil && strings.TrimSpace(dfRule.ReplyText) != "" {
			if ok, _ := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); ok {
				budgetReserved = true
				replyText = strings.TrimSpace(dfRule.ReplyText)
				replySource = "default_fallback"
			}
		}
	}

	if strings.TrimSpace(replyText) == "" {
		if multimodalFallback == "image" {
			buyerLabel := firstNonEmpty(strings.TrimSpace(req.BuyerNick), strings.TrimSpace(req.PeerID))
			dispatchMultimodalAlert(req, cid, "buyer_media_alert", "买家发送了图片消息",
				fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：%s", buyerLabel, cid, truncateRunes(effContent, 200)))
			return sendMultimodalHoldingReply(ctx, store, req, cid, cfg, alreadyPaused, budgetReserved,
				"亲您好，已收到您发送的图片，已通知人工客服为您核实处理，请稍候～", nowUTC)
		}
		if multimodalFallback == "video" {
			return sendMultimodalHoldingReply(ctx, store, req, cid, cfg, alreadyPaused, budgetReserved,
				"亲您好，已收到您发送的视频消息，已通知人工客服尽快为您查看处理，请稍候～", nowUTC)
		}
		return AutoReplyOutcome{SkippedReason: "no_rule_or_ai_disabled", Intent: intent, FloorPrice: floorPrice}
	}

	if req.SendTextFn == nil {
		return AutoReplyOutcome{SkippedReason: "no_sender", Intent: intent, FloorPrice: floorPrice}
	}

	// Pre-record auto outbound BEFORE network send so concurrent WS echo never triggers takeover pause!
	RecordAutoOutbound(req.AccountDBID, cid, replyText)
	serverMsgID, err := req.SendTextFn(ctx, req.AccountDBID, cid, req.PeerID, replyText)
	if err != nil {
		return AutoReplyOutcome{SkippedReason: "send_failed", Intent: intent, FloorPrice: floorPrice}
	}
	if !budgetReserved {
		RecordAutoReplySent(req.AccountDBID, cid, nowUTC)
	}

	persistAutoReplyToDB(ctx, store, req, cid, serverMsgID, replyText, nowUTC)

	return AutoReplyOutcome{
		Replied:            true,
		Source:             replySource,
		ReplyText:          replyText,
		Intent:             intent,
		FloorPrice:         floorPrice,
		TriggeredGuardrail: triggeredGuardrail,
	}
}

func persistAutoReplyToDB(ctx context.Context, store *db.Store, req IncomingAutoReplyRequest, cid, serverMsgID, replyText string, nowUTC time.Time) {
	if store == nil || store.DB == nil {
		return
	}
	replyAt := db.NowUTC()
	if !nowUTC.IsZero() && !req.NowUTC.IsZero() {
		replyAt = req.NowUTC
	}
	replyExtID := strings.TrimSpace(serverMsgID)
	if replyExtID == "" {
		replyExtID = "autoreply-" + GenerateUUID()
	}
	if _, mErr := UpsertChatMessage(ctx, store, req.AccountDBID, NormalizedMessage{
		ExternalID: replyExtID,
		SessionID:  cid,
		SenderID:   req.MyUID,
		SenderNick: req.SellerNickname,
		ItemID:     req.ItemID,
		Direction:  "out",
		Content:    replyText,
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &replyAt,
	}, "auto"); mErr != nil {
		slog.Warn("persist auto-reply chat message failed", "account_id", req.AccountDBID, "conversation_id", cid, "err", mErr)
	}
	if cErr := UpsertChatConversation(ctx, store, req.AccountDBID, NormalizedSession{
		ConversationID:       cid,
		PeerID:               req.PeerID,
		ItemID:               req.ItemID,
		LastMessage:          replyText,
		LastMessageAt:        &replyAt,
		LastMessageDirection: "out",
		Unread:               0,
	}); cErr != nil {
		slog.Warn("persist auto-reply chat conversation failed", "account_id", req.AccountDBID, "conversation_id", cid, "err", cErr)
	}
}

func sendMultimodalHoldingReply(
	ctx context.Context,
	store *db.Store,
	req IncomingAutoReplyRequest,
	cid string,
	cfg AICSConfig,
	alreadyPaused bool,
	budgetReserved bool,
	holdingText string,
	nowUTC time.Time,
) AutoReplyOutcome {
	if alreadyPaused {
		return AutoReplyOutcome{SkippedReason: "human_takeover_paused"}
	}
	if req.SendTextFn == nil {
		return AutoReplyOutcome{SkippedReason: "no_sender"}
	}
	if !cfg.AIEnabled || !cfg.AICSEnabled {
		return AutoReplyOutcome{SkippedReason: "no_rule_or_ai_disabled"}
	}
	if !budgetReserved {
		if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
			return AutoReplyOutcome{SkippedReason: "rate_limited"}
		}
		if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
			return AutoReplyOutcome{SkippedReason: reason}
		}
	}
	replyText, _ := SanitizeAICompliance(ctx, store, holdingText)
	if strings.TrimSpace(replyText) == "" {
		replyText = holdingText
	}
	RecordAutoOutbound(req.AccountDBID, cid, replyText)
	serverMsgID, err := req.SendTextFn(ctx, req.AccountDBID, cid, req.PeerID, replyText)
	if err != nil {
		return AutoReplyOutcome{SkippedReason: "send_failed"}
	}
	persistAutoReplyToDB(ctx, store, req, cid, serverMsgID, replyText, nowUTC)
	return AutoReplyOutcome{
		Replied:   true,
		Source:    "ai_cs",
		ReplyText: replyText,
	}
}

func persistAudioTranscriptToDB(ctx context.Context, store *db.Store, accountDBID int64, cid string, msgDBID int64, transcript string) {
	if store == nil || store.DB == nil || strings.TrimSpace(transcript) == "" {
		return
	}
	var (
		targetID    int64
		payloadJSON string
		qErr        error
	)
	if msgDBID > 0 {
		qErr = store.DB.QueryRowContext(ctx, `
			SELECT id, COALESCE(payload_json, '{}') FROM messages WHERE id = ? LIMIT 1
		`, msgDBID).Scan(&targetID, &payloadJSON)
	} else {
		qErr = store.DB.QueryRowContext(ctx, `
			SELECT id, COALESCE(payload_json, '{}') FROM messages
			WHERE account_id = ? AND conversation_id = ? AND msg_type = 'audio'
			ORDER BY id DESC LIMIT 1
		`, accountDBID, cid).Scan(&targetID, &payloadJSON)
	}
	if qErr != nil || targetID <= 0 {
		return
	}
	payload := make(map[string]any)
	if strings.TrimSpace(payloadJSON) != "" {
		_ = UnmarshalJSONPreserveInts([]byte(payloadJSON), &payload)
		if payload == nil {
			payload = make(map[string]any)
		}
	}
	payload["transcript"] = strings.TrimSpace(transcript)
	raw, mErr := json.Marshal(payload)
	if mErr != nil {
		return
	}
	if _, uErr := store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, string(raw), targetID); uErr != nil {
		slog.Warn("persist audio transcript failed", "message_id", targetID, "err", uErr)
	}
}

func dispatchMultimodalAlert(req IncomingAutoReplyRequest, cid, event, title, detail string) {
	if req.NotifyFn == nil {
		return
	}
	if !shouldSendAlertWithCooldown(req.AccountDBID, cid, event, 10*time.Minute) {
		return
	}
	notifyFn := req.NotifyFn
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		notifyFn(bgCtx, event, title, detail)
	}()
}

// CanSpendAutoReplyBudget performs a non-mutating check of per-minute rate limit,
// per-conversation daily cap, global daily cap, and consecutive auto-reply limit
// before invoking paid multimodal (Whisper/Vision) or chat LLM APIs.
func CanSpendAutoReplyBudget(accountDBID int64, conversationID string, nowUTC time.Time, cfg AICSConfig) (bool, string) {
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return false, "invalid_conversation"
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	maxPerMin := cfg.RateLimitPerMin
	if maxPerMin <= 0 {
		maxPerMin = defaultRateLimitPerMin
	}
	maxDailyConv := cfg.MaxDailyPerConv
	if maxDailyConv <= 0 {
		maxDailyConv = defaultMaxDailyPerConv
	}
	maxDailyGlobal := cfg.MaxDailyGlobal
	if maxDailyGlobal <= 0 {
		maxDailyGlobal = defaultMaxDailyGlobal
	}
	maxConsec := cfg.MaxConsecutiveAuto
	if maxConsec <= 0 {
		maxConsec = defaultMaxConsecutiveAuto
	}

	key := fmt.Sprintf("%d:%s", accountDBID, cid)
	day := nowUTC.UTC().Format("2006-01-02")
	cutoff := nowUTC.Add(-1 * time.Minute)

	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()

	if dailyBudgetDay == day {
		if dailyConvCount[key] >= maxDailyConv {
			return false, "daily_conv_limit"
		}
		if dailyGlobalCount >= maxDailyGlobal {
			return false, "daily_global_limit"
		}
	}
	if consecutiveAutoCount[key] >= maxConsec {
		return false, "consecutive_auto_limit"
	}
	recent := 0
	for _, ts := range rateLimitMap[key] {
		if ts.After(cutoff) {
			recent++
		}
	}
	if recent >= maxPerMin {
		return false, "rate_limited"
	}
	return true, ""
}

func maybeTriggerSellerAlert(req IncomingAutoReplyRequest, cid, content, intent string, bulkQty int) {
	if req.NotifyFn == nil {
		return
	}
	var event, title, detail string
	buyerLabel := strings.TrimSpace(req.BuyerNick)
	if buyerLabel == "" {
		buyerLabel = strings.TrimSpace(req.PeerID)
	}
	switch intent {
	case IntentHumanHandover:
		event = "human_cs_requested"
		title = "买家请求人工客服介入"
		detail = fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：%s", buyerLabel, cid, truncateRunes(content, 200))
	case IntentRefundDispute:
		event = "buyer_dispute_alert"
		title = "买家售后/退款风险提醒"
		detail = fmt.Sprintf("**买家**：%s\n**会话**：`%s`\n**消息**：%s", buyerLabel, cid, truncateRunes(content, 200))
	case IntentBulkOrder:
		event = "bulk_order_inquiry"
		title = "买家大宗/批量采购咨询"
		detail = fmt.Sprintf("**买家**：%s（意向数量 ≥ %d）\n**会话**：`%s`\n**消息**：%s", buyerLabel, bulkQty, cid, truncateRunes(content, 200))
	default:
		return
	}
	if !shouldSendAlertWithCooldown(req.AccountDBID, cid, event, 10*time.Minute) {
		return
	}
	notifyFn := req.NotifyFn
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		notifyFn(bgCtx, event, title, detail)
	}()
}
