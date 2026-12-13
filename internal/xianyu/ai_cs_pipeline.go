package xianyu

import (
	"context"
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
	MaxDiscountPct  *float64          `json:"max_discount_pct"`
	UpstreamCostCNY float64           `json:"upstream_cost_cny"`
	ItemDescription string            `json:"item_description"`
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

	maxDisc := cfg.MaxDiscountPct
	if in.MaxDiscountPct != nil {
		maxDisc = clampFloat(*in.MaxDiscountPct, 0, 90)
	}
	inStock := true
	if in.InStock != nil {
		inStock = *in.InStock
	}

	intent, buyerOffer, _ := ClassifyBuyerIntent(msg)
	floorPrice, bargainingAllowed := ComputeBargainingFloor(in.ItemPrice, maxDisc, in.UpstreamCostCNY, in.MinProfitCNY)
	floorPrice, bargainingAllowed = HoldFirstBargain(intent, in.History, in.ItemPrice, floorPrice, bargainingAllowed)

	pub := AICSPublicItemContext{
		ItemTitle:         strings.TrimSpace(in.ItemTitle),
		ItemPriceCNY:      in.ItemPrice,
		InStock:           inStock,
		PublicDescription: strings.TrimSpace(in.ItemDescription),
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

// MatchKeywordReplyRule evaluates deterministic exact/contains/regex reply_rules for an incoming buyer message.
func MatchKeywordReplyRule(ctx context.Context, store *db.Store, accountDBID int64, itemID, content string) string {
	if store == nil || store.DB == nil {
		return ""
	}
	text := strings.TrimSpace(content)
	if text == "" {
		return ""
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT item_id, keyword, match_type, reply_text
		FROM reply_rules
		WHERE enabled = 1 AND (account_id IS NULL OR account_id = ?)
		ORDER BY id ASC
	`, accountDBID)
	if err != nil {
		return ""
	}
	defer rows.Close()

	lowerText := strings.ToLower(text)
	for rows.Next() {
		var ruleItemID, kw, matchType, replyText string
		if rows.Scan(&ruleItemID, &kw, &matchType, &replyText) != nil {
			continue
		}
		if strings.TrimSpace(ruleItemID) != "" && strings.TrimSpace(ruleItemID) != strings.TrimSpace(itemID) {
			continue
		}
		k := strings.TrimSpace(kw)
		if k == "" || strings.TrimSpace(replyText) == "" {
			continue
		}
		matched := false
		switch strings.ToLower(strings.TrimSpace(matchType)) {
		case "exact":
			matched = strings.EqualFold(text, k)
		case "regex":
			if re, rErr := compileCachedKeywordRegex(k); rErr == nil {
				matched = re.MatchString(text)
			}
		default:
			matched = strings.Contains(lowerText, strings.ToLower(k))
		}
		if matched {
			return replyText
		}
	}
	return ""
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
	AccountDBID    int64
	MyUID          string
	SellerNickname string
	ConversationID string
	PeerID         string
	BuyerNick      string
	ItemID         string
	Direction      string
	MsgType        string
	Content        string
	Payload        map[string]any
	IsPaidEvent    bool
	FallbackAI     AIConfig
	SendTextFn     func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error)
	NotifyFn       func(ctx context.Context, event, title, markdown string)
	NowUTC         time.Time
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

	effContent := strings.TrimSpace(req.Content)
	if strings.EqualFold(req.MsgType, "audio") && (effContent == "" || isMediaPlaceholder(effContent)) && req.Payload != nil {
		if tr := strings.TrimSpace(mapStr(req.Payload, "transcript")); tr != "" {
			effContent = tr
		}
	}

	// (a) Filter out non-buyer / system / empty / card messages.
	if !ShouldProcessIncomingMessage(req.Direction, req.MsgType, effContent, req.PeerID, req.MyUID, req.IsPaidEvent) {
		return AutoReplyOutcome{SkippedReason: "filtered_message_type"}
	}

	cid := stripGoofishDomain(req.ConversationID)
	if cid == "" {
		return AutoReplyOutcome{SkippedReason: "empty_conversation_id"}
	}

	// Classify buyer intent & dispatch urgent seller notifications asynchronously even if AI CS isn't replying,
	// or right before replying (human handover / refund dispute / bulk order).
	intent, buyerOffer, bulkQty := ClassifyBuyerIntent(effContent)
	maybeTriggerSellerAlert(req, cid, effContent, intent, bulkQty)

	// (b) Check Human Takeover Pause: if paused, skip auto-reply completely!
	if paused, _ := IsConversationAIPaused(ctx, store, req.AccountDBID, cid, nowUTC); paused {
		return AutoReplyOutcome{SkippedReason: "human_takeover_paused", Intent: intent}
	}

	cfg := LoadAICSConfig(ctx, store, req.FallbackAI)

	// (c) Per-conversation rate limit / loop guard.
	if !AllowAutoReply(ctx, store, req.AccountDBID, cid, cfg.RateLimitPerMin, nowUTC) {
		return AutoReplyOutcome{SkippedReason: "rate_limited", Intent: intent}
	}

	// (d1) Fast deterministic keyword auto-reply rules first.
	replyText := ""
	replySource := ""
	var floorPrice float64
	var triggeredGuardrail bool
	budgetReserved := false

	if kwReply := MatchKeywordReplyRule(ctx, store, req.AccountDBID, req.ItemID, effContent); strings.TrimSpace(kwReply) != "" {
		if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
			return AutoReplyOutcome{SkippedReason: reason, Intent: intent}
		}
		budgetReserved = true
		replyText = strings.TrimSpace(kwReply)
		replySource = "keyword"
	} else if cfg.AIEnabled && cfg.AICSEnabled {
		// (d2) Invoke Context-Aware AI Smart Customer Service.
		pub, history, floor, bargainingAllowed, redactions := LoadAICSContextFromDB(
			ctx, store, req.AccountDBID, cid, req.ItemID, cfg.MaxDiscountPct,
		)
		floorPrice = floor

		// Strip trailing history entry if it equals the just-inserted incoming message so we don't duplicate it.
		if len(history) > 0 && history[len(history)-1].Role == "user" && strings.TrimSpace(history[len(history)-1].Content) == effContent {
			history = history[:len(history)-1]
		}

		floor, bargainingAllowed = HoldFirstBargain(intent, history, pub.ItemPriceCNY, floor, bargainingAllowed)
		floorPrice = floor

		if intent == IntentHumanHandover {
			if ok, reason := ReserveAutoReplyBudget(req.AccountDBID, cid, cfg, nowUTC); !ok {
				return AutoReplyOutcome{SkippedReason: reason, Intent: intent, FloorPrice: floor}
			}
			budgetReserved = true
			replyText = localFallbackCSReply(IntentHumanHandover, pub, floor, bargainingAllowed, buyerOffer)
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

	replyAt := db.NowUTC()
	if !req.NowUTC.IsZero() {
		replyAt = req.NowUTC
	}
	replyExtID := strings.TrimSpace(serverMsgID)
	if replyExtID == "" {
		replyExtID = "autoreply-" + GenerateUUID()
	}
	if store != nil && store.DB != nil {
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

	return AutoReplyOutcome{
		Replied:            true,
		Source:             replySource,
		ReplyText:          replyText,
		Intent:             intent,
		FloorPrice:         floorPrice,
		TriggeredGuardrail: triggeredGuardrail,
	}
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
