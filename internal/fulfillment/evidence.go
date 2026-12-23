package fulfillment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

func formatDualTimestamp(raw sql.NullString) string {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return ""
	}
	t, err := db.ParseUTCTime(raw.String)
	if err != nil {
		return raw.String
	}
	return fmt.Sprintf("%s (CST %s)", t.UTC().Format("2006-01-02 15:04:05 UTC"), t.In(shanghaiLoc).Format("2006-01-02 15:04:05"))
}

// WarrantyDescription returns a buyer-facing Chinese description for the given warranty type.
func WarrantyDescription(warrantyType string) string {
	switch strings.ToLower(strings.TrimSpace(warrantyType)) {
	case "first_login":
		return "仅保首登（买家首次成功登录即完成履约，后续因个人环境/违规操作导致的异常不在质保范围内）"
	case "redeem_code":
		return "兑换码/卡密保激活（站内发货后首次成功激活即完成履约，一经兑换不支持退换）"
	case "full_period":
		return "周期质保（质保期内非人为原因可按约定协助处理或换新）"
	case "none":
		return "虚拟卡密/激活码一经发出即视为已使用，不支持无理由退换"
	default:
		return "虚拟数字商品，一经站内交付即视为履约完成"
	}
}

// BuildEvidencePack constructs a structured types.EvidencePack and ready-to-paste
// Xianyu Small-Court (闲鱼小法庭) dispute rebuttal Markdown document for the given order.
func BuildEvidencePack(ctx context.Context, store *db.Store, orderID int64) (*types.EvidencePack, error) {
	pack, _, _, err := buildEvidenceDetails(ctx, store, orderID)
	return pack, err
}

func buildEvidenceDetails(ctx context.Context, store *db.Store, orderID int64) (*types.EvidencePack, string, []string, error) {
	if store == nil || store.DB == nil {
		return nil, "", nil, fmt.Errorf("store is nil")
	}

	var (
		orderNo        string
		channel        sql.NullString
		accountID      int64
		productID      sql.NullInt64
		buyerNick      string
		buyerID        string
		itemTitle      string
		conversationID string
		amount         float64
		orderStatus    string
		paidAt         sql.NullString
		shippedAt      sql.NullString
		completedAt    sql.NullString
	)
	rdb := store.Reader()
	err := rdb.QueryRowContext(ctx, `
		SELECT order_no, channel, account_id, product_id, buyer_nick, buyer_id,
		       item_title, conversation_id, amount, status, paid_at, shipped_at, completed_at
		FROM orders WHERE id = ?
	`, orderID).Scan(
		&orderNo, &channel, &accountID, &productID, &buyerNick, &buyerID,
		&itemTitle, &conversationID, &amount, &orderStatus, &paidAt, &shippedAt, &completedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil, fmt.Errorf("订单不存在 (id=%d)", orderID)
	}
	if err != nil {
		return nil, "", nil, fmt.Errorf("query order: %w", err)
	}

	warrantyType := "first_login"
	productDesc := ""
	if productID.Valid {
		var wt, desc sql.NullString
		if qErr := rdb.QueryRowContext(ctx, `SELECT warranty_type, description FROM products WHERE id = ?`, productID.Int64).Scan(&wt, &desc); qErr == nil {
			if wt.Valid && strings.TrimSpace(wt.String) != "" {
				warrantyType = wt.String
			}
			if desc.Valid {
				productDesc = strings.TrimSpace(desc.String)
			}
		}
	}

	var (
		fulfillmentState string
		fulfillmentMode  string
		externalOrderID  string
		deliveredContent string
		fulfillUpdatedAt sql.NullString
	)
	err = rdb.QueryRowContext(ctx, `
		SELECT status, mode, external_order_id, delivered_content, updated_at
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(&fulfillmentState, &fulfillmentMode, &externalOrderID, &deliveredContent, &fulfillUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		fulfillmentState = "none"
	} else if err != nil {
		return nil, "", nil, fmt.Errorf("query fulfillment: %w", err)
	}

	// Fetch stock SHA-256 proof if inventory was consumed or locked for this order.
	var stockHashes []string
	if err := func() error {
		hashRows, qErr := rdb.QueryContext(ctx, `SELECT content_hash FROM inventory_items WHERE (order_id = ? OR locked_order_id = ?) AND content_hash != ''`, orderID, orderID)
		if qErr != nil {
			return qErr
		}
		defer hashRows.Close()
		for hashRows.Next() {
			var h string
			if scanErr := hashRows.Scan(&h); scanErr != nil {
				return scanErr
			}
			if h != "" {
				stockHashes = append(stockHashes, h)
			}
		}
		return hashRows.Err()
	}(); err != nil {
		return nil, "", nil, fmt.Errorf("query inventory hashes: %w", err)
	}

	// Fetch station-internal IM messages for this conversation.
	var messages []types.EvidenceMessage
	if strings.TrimSpace(conversationID) != "" {
		if err := func() error {
			msgRows, qErr := rdb.QueryContext(ctx, `
				SELECT direction, COALESCE(NULLIF(sender_nick,''), NULLIF(buyer_name,''), sender_id, ''), content, created_at
				FROM messages
				WHERE account_id = ? AND conversation_id = ?
				ORDER BY created_at ASC, id ASC
				LIMIT 100
			`, accountID, conversationID)
			if qErr != nil {
				return qErr
			}
			defer msgRows.Close()
			for msgRows.Next() {
				var dir, sender, content string
				var createdRaw sql.NullString
				if scanErr := msgRows.Scan(&dir, &sender, &content, &createdRaw); scanErr != nil {
					return scanErr
				}
				messages = append(messages, types.EvidenceMessage{
					Direction: dir,
					Sender:    sender,
					Content:   content,
					CreatedAt: formatDualTimestamp(createdRaw),
				})
			}
			return msgRows.Err()
		}(); err != nil {
			return nil, "", nil, fmt.Errorf("query conversation messages: %w", err)
		}
	}

	ch := "xianyu"
	if channel.Valid && strings.TrimSpace(channel.String) != "" {
		ch = channel.String
	}
	buyerDisplay := buyerNick
	if strings.TrimSpace(buyerDisplay) == "" {
		buyerDisplay = buyerID
	}

	now := time.Now().UTC()
	pack := &types.EvidencePack{
		OrderNo:          orderNo,
		Channel:          ch,
		AccountID:        accountID,
		BuyerNick:        buyerDisplay,
		ItemTitle:        itemTitle,
		AmountCNY:        amount,
		WarrantyType:     warrantyType,
		OrderStatus:      orderStatus,
		FulfillmentState: fulfillmentState,
		FulfillmentMode:  fulfillmentMode,
		DeliveredContent: deliveredContent,
		PaidAt:           formatDualTimestamp(paidAt),
		ShippedAt:        formatDualTimestamp(shippedAt),
		CompletedAt:      formatDualTimestamp(completedAt),
		Messages:         messages,
		GeneratedAt:      now,
	}

	pack.MarkdownSummary = renderEvidenceMarkdown(pack, productDesc, fulfillmentMode, externalOrderID, stockHashes)
	return pack, externalOrderID, stockHashes, nil
}

func renderEvidenceMarkdown(
	p *types.EvidencePack,
	productDesc string,
	mode string,
	externalOrderID string,
	stockHashes []string,
) string {
	var b strings.Builder
	b.WriteString("# 闲鱼小法庭虚拟商品举证包\n\n")
	b.WriteString("## 一、订单与商品快照\n")
	b.WriteString(fmt.Sprintf("- **订单编号**：`%s`（渠道：`%s`）\n", p.OrderNo, p.Channel))
	b.WriteString(fmt.Sprintf("- **商品标题**：%s\n", p.ItemTitle))
	b.WriteString(fmt.Sprintf("- **成交金额**：¥%.2f\n", p.AmountCNY))
	b.WriteString(fmt.Sprintf("- **买家信息**：%s\n", p.BuyerNick))
	b.WriteString(fmt.Sprintf("- **订单状态**：%s / 履约状态：%s\n", p.OrderStatus, p.FulfillmentState))
	b.WriteString(fmt.Sprintf("- **质保条款**：`%s` — %s\n", p.WarrantyType, WarrantyDescription(p.WarrantyType)))
	if productDesc != "" {
		b.WriteString(fmt.Sprintf("- **商品说明快照**：%s\n", productDesc))
	}
	if p.PaidAt != "" {
		b.WriteString(fmt.Sprintf("- **付款时间**：%s\n", p.PaidAt))
	}
	if p.ShippedAt != "" {
		b.WriteString(fmt.Sprintf("- **发货时间**：%s\n", p.ShippedAt))
	}
	if p.CompletedAt != "" {
		b.WriteString(fmt.Sprintf("- **完成时间**：%s\n", p.CompletedAt))
	}

	b.WriteString("\n## 二、履约与不可篡改凭证\n")
	b.WriteString(fmt.Sprintf("- **发货模式**：`%s`\n", mode))
	if externalOrderID != "" {
		b.WriteString(fmt.Sprintf("- **上游供货订单号 (`external_order_id`)**：`%s`\n", externalOrderID))
	}
	if len(stockHashes) > 0 {
		b.WriteString(fmt.Sprintf("- **库存卡密 SHA-256 指纹**：`%s`\n", strings.Join(stockHashes, "`, `")))
	}
	if strings.TrimSpace(p.DeliveredContent) != "" {
		b.WriteString(fmt.Sprintf("- **站内交付原文**：\n```\n%s\n```\n", p.DeliveredContent))
	}

	b.WriteString("\n## 三、站内 IM 聊天与发货记录（UTC / 北京时间）\n")
	if len(p.Messages) == 0 {
		b.WriteString("（暂无同步到的站内聊天记录，请配合闲鱼 APP 站内聊天截图提交）\n")
	} else {
		for _, m := range p.Messages {
			dirLabel := "买家"
			if m.Direction == "out" {
				dirLabel = "卖家"
			} else if m.Direction == "system" {
				dirLabel = "系统"
			}
			b.WriteString(fmt.Sprintf("- [%s] **%s** (%s): %s\n", m.CreatedAt, dirLabel, m.Sender, strings.ReplaceAll(m.Content, "\n", " ")))
		}
	}

	b.WriteString("\n## 四、小法庭一键申诉话术（直接复制粘贴）\n")
	b.WriteString("> 各位评审员您好：本订单为数字化虚拟商品（")
	b.WriteString(p.ItemTitle)
	b.WriteString("），依据《消费者权益保护法》第二十五条及闲鱼虚拟商品交易规范，数字化商品一经交付即视为已消费，不适用七天无理由退货。")
	b.WriteString("卖家已于买家付款后第一时间通过闲鱼站内聊天完整交付凭证")
	if externalOrderID != "" {
		b.WriteString(fmt.Sprintf("（上游采购单号 %s 可核验）", externalOrderID))
	} else if len(stockHashes) > 0 {
		b.WriteString(fmt.Sprintf("（唯一卡密校验码 %s）", stockHashes[0][:min(16, len(stockHashes[0]))]))
	}
	b.WriteString("，且商品详情页已明确告知质保范围（")
	b.WriteString(WarrantyDescription(p.WarrantyType))
	b.WriteString("）。发货记录、时间戳及聊天记录均在闲鱼站内完整留存，请评审员核实并支持卖家拒绝无理退款，感谢公正裁决！\n")

	b.WriteString(fmt.Sprintf("\n---\n*证据包生成时间：%s (CST %s)*\n",
		p.GeneratedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
		p.GeneratedAt.In(shanghaiLoc).Format("2006-01-02 15:04:05"),
	))
	return b.String()
}

type refundLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	refundPushMu    sync.Mutex
	refundPushLocks = make(map[int64]*refundLockEntry)
)

func acquireRefundPushLock(orderID int64) func() {
	refundPushMu.Lock()
	entry, ok := refundPushLocks[orderID]
	if !ok {
		entry = &refundLockEntry{}
		refundPushLocks[orderID] = entry
	}
	entry.refs++
	refundPushMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		refundPushMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(refundPushLocks, orderID)
		}
		refundPushMu.Unlock()
	}
}

func truncateUTF8MaxBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	suffix := "\n…（更多举证明细请在后台订单详情查看）"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		limit = maxBytes
		suffix = ""
	}
	n := 0
	for i := range s {
		if i > limit {
			break
		}
		n = i
	}
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return s[:n] + suffix
}

func formatRefundingEvidenceMarkdown(pack *types.EvidencePack, externalOrderID string, stockHashes []string) string {
	var b strings.Builder
	b.WriteString("### ⚠️ 买家申请退款 · 小法庭举证包\n")
	b.WriteString(fmt.Sprintf("- **订单号**：`%s`（渠道：`%s`）\n", pack.OrderNo, pack.Channel))
	b.WriteString(fmt.Sprintf("- **商品**：%s\n", pack.ItemTitle))
	b.WriteString(fmt.Sprintf("- **金额**：¥%.2f | **买家**：%s\n", pack.AmountCNY, pack.BuyerNick))
	b.WriteString(fmt.Sprintf("- **订单/履约状态**：`%s` / `%s`\n", pack.OrderStatus, pack.FulfillmentState))
	b.WriteString(fmt.Sprintf("- **质保规则**：`%s`（%s）\n", pack.WarrantyType, WarrantyDescription(pack.WarrantyType)))

	modeLabel := strings.TrimSpace(pack.FulfillmentMode)
	if modeLabel == "" {
		modeLabel = "unknown"
	}
	b.WriteString(fmt.Sprintf("- **交付凭证**：模式 `%s`", modeLabel))
	if strings.TrimSpace(externalOrderID) != "" {
		b.WriteString(fmt.Sprintf("，上游单号 `%s`", strings.TrimSpace(externalOrderID)))
	}
	if len(stockHashes) > 0 {
		h := stockHashes[0]
		if len(h) > 16 {
			h = h[:16]
		}
		b.WriteString(fmt.Sprintf("，卡密 SHA-256 前缀 `%s`", h))
	}
	b.WriteByte('\n')

	if pack.PaidAt != "" || pack.ShippedAt != "" {
		b.WriteString(fmt.Sprintf("- **时间轴**：付款 %s / 发货 %s\n", pack.PaidAt, pack.ShippedAt))
	}

	b.WriteString("\n**近期站内聊天记录**\n")
	if len(pack.Messages) == 0 {
		b.WriteString("（暂无同步到的站内聊天记录）\n")
	} else {
		start := len(pack.Messages) - 3
		if start < 0 {
			start = 0
		}
		for _, m := range pack.Messages[start:] {
			dirLabel := "买家"
			if m.Direction == "out" {
				dirLabel = "卖家"
			} else if m.Direction == "system" {
				dirLabel = "系统"
			}
			cleanContent := db.RedactOrderLogText(strings.ReplaceAll(strings.TrimSpace(m.Content), "\n", " "))
			if runes := []rune(cleanContent); len(runes) > 120 {
				cleanContent = string(runes[:120]) + "…"
			}
			b.WriteString(fmt.Sprintf("- [%s] **%s**: %s\n", m.CreatedAt, dirLabel, cleanContent))
		}
	}

	b.WriteString("\n**小法庭一键申诉话术**\n> 本订单为数字化虚拟商品（")
	b.WriteString(pack.ItemTitle)
	b.WriteString("），依据《消费者权益保护法》第二十五条及平台虚拟商品交易规范，一经站内交付即视为已消费，不适用七天无理由退货。卖家已第一时间完成站内交付")
	if strings.TrimSpace(externalOrderID) != "" {
		b.WriteString(fmt.Sprintf("（上游单号 %s 可核验）", strings.TrimSpace(externalOrderID)))
	} else if len(stockHashes) > 0 {
		h := stockHashes[0]
		if len(h) > 16 {
			h = h[:16]
		}
		b.WriteString(fmt.Sprintf("（卡密校验前缀 %s）", h))
	}
	b.WriteString("，请评审员支持卖家拒绝无理退款。")

	return truncateUTF8MaxBytes(b.String(), 3500)
}

// PushRefundingEvidencePack builds and pushes a WeCom-safe dispute evidence pack once per order
// (serialized per orderID in-process and idempotent via order_operation_logs REFUND_ALERT).
func PushRefundingEvidencePack(
	ctx context.Context,
	store *db.Store,
	notifyFn func(ctx context.Context, event, title, markdown string) error,
	orderID int64,
	actor string,
) (pushed bool, err error) {
	if store == nil || store.DB == nil || orderID <= 0 {
		return false, fmt.Errorf("invalid store or orderID")
	}
	if err := db.EnsureRefactorMigrations(ctx, store.DB); err != nil {
		return false, fmt.Errorf("ensure refactor migrations: %w", err)
	}

	unlock := acquireRefundPushLock(orderID)
	defer unlock()

	var exists int
	qErr := store.Reader().QueryRowContext(ctx, `
		SELECT 1 FROM order_operation_logs
		WHERE order_id = ? AND event_type = ? AND metadata_json LIKE '%"evidence_pushed":true%'
		LIMIT 1
	`, orderID, db.OrderEventRefundAlert).Scan(&exists)
	if qErr == nil && exists == 1 {
		return false, nil
	}

	pack, externalOrderID, stockHashes, err := buildEvidenceDetails(ctx, store, orderID)
	if err != nil {
		return false, err
	}

	md := formatRefundingEvidenceMarkdown(pack, externalOrderID, stockHashes)
	if notifyFn != nil {
		title := fmt.Sprintf("买家申请退款 · 举证包已就绪 (%s)", pack.OrderNo)
		if nErr := notifyFn(ctx, "order_refunding", title, md); nErr != nil {
			return false, fmt.Errorf("push refunding evidence pack: %w", nErr)
		}
	}

	effActor := strings.TrimSpace(actor)
	if effActor == "" {
		effActor = "scheduler"
	}
	metaBytes, mErr := json.Marshal(map[string]any{
		"evidence_pushed": true,
		"order_no":        pack.OrderNo,
		"amount_cny":      pack.AmountCNY,
	})
	metaStr := `{"evidence_pushed":true}`
	if mErr == nil {
		metaStr = string(metaBytes)
	}
	if lErr := store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:      orderID,
		OrderNo:      pack.OrderNo,
		SKUKey:       "default",
		EventType:    db.OrderEventRefundAlert,
		Stage:        "post_sale",
		Actor:        effActor,
		Status:       "warn",
		Summary:      fmt.Sprintf("订单进入退款中，已自动生成并推送小法庭举证包（%s，¥%.2f）", pack.OrderNo, pack.AmountCNY),
		MetadataJSON: metaStr,
	}); lErr != nil {
		return false, lErr
	}
	return true, nil
}
