package fulfillment

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
)

// SpecMapping mirrors a row in `product_spec_mappings`.
type SpecMapping struct {
	ID             int64  `json:"id"`
	AccountID      int64  `json:"account_id"`
	PlatformItemID string `json:"platform_item_id"`
	SpecKeyword    string `json:"spec_keyword"`
	ProductID      int64  `json:"product_id"`
	Priority       int    `json:"priority"`
	Enabled        bool   `json:"enabled"`
	CreatedAt      string `json:"created_at"`
}

type specCandidate struct {
	id             int64
	accountID      int64
	platformItemID string
	specKeyword    string
	lowerKeyword   string
	kwRuneLen      int
	productID      int64
	priority       int
}

func loadActiveSpecCandidates(ctx context.Context, store *db.Store, accountID int64, platformItemID string) []specCandidate {
	if store == nil || store.Reader() == nil {
		return nil
	}
	iid := strings.TrimSpace(platformItemID)
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT m.id, m.account_id, m.platform_item_id, m.spec_keyword, m.product_id, m.priority
		FROM product_spec_mappings m
		JOIN products p ON p.id = m.product_id
		WHERE m.enabled = 1
		  AND p.active = 1
		  AND (m.account_id = 0 OR m.account_id = ?)
		  AND (m.platform_item_id = '' OR m.platform_item_id = ?)
	`, accountID, iid)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var list []specCandidate
	for rows.Next() {
		var c specCandidate
		if err := rows.Scan(&c.id, &c.accountID, &c.platformItemID, &c.specKeyword, &c.productID, &c.priority); err != nil {
			continue
		}
		kw := strings.TrimSpace(c.specKeyword)
		if kw == "" || c.productID <= 0 {
			continue
		}
		c.platformItemID = strings.TrimSpace(c.platformItemID)
		c.specKeyword = kw
		c.lowerKeyword = strings.ToLower(kw)
		c.kwRuneLen = len([]rune(kw))
		list = append(list, c)
	}

	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.priority != b.priority {
			return a.priority > b.priority
		}
		if a.kwRuneLen != b.kwRuneLen {
			return a.kwRuneLen > b.kwRuneLen
		}
		aItemSpec := a.platformItemID != "" && a.platformItemID == iid
		bItemSpec := b.platformItemID != "" && b.platformItemID == iid
		if aItemSpec != bItemSpec {
			return aItemSpec
		}
		aAccSpec := a.accountID > 0 && a.accountID == accountID
		bAccSpec := b.accountID > 0 && b.accountID == accountID
		if aAccSpec != bAccSpec {
			return aAccSpec
		}
		return a.id < b.id
	})
	return list
}

// MatchSpecMapping resolves product_id from `product_spec_mappings` matching
// `(platform_item_id == itemID OR platform_item_id == '')` and `(account_id == 0 OR account_id == accountID)`,
// ordered by `priority DESC, length(spec_keyword) DESC`.
// When `skuSpec` is non-empty, it evaluates `skuSpec` first so multi-spec listings whose title
// mentions multiple specs (e.g. "月卡/季卡/年卡") never false-match another spec; if no rule matches
// `skuSpec` (or `skuSpec` is empty), it falls back to matching `itemTitle`.
func MatchSpecMapping(ctx context.Context, store *db.Store, accountID int64, platformItemID, skuSpec, itemTitle string) *int64 {
	spec := strings.TrimSpace(skuSpec)
	title := strings.TrimSpace(itemTitle)
	if spec == "" && title == "" {
		return nil
	}
	candidates := loadActiveSpecCandidates(ctx, store, accountID, platformItemID)
	if len(candidates) == 0 {
		return nil
	}
	if spec != "" {
		lowerSpec := strings.ToLower(spec)
		for _, c := range candidates {
			if strings.Contains(lowerSpec, c.lowerKeyword) {
				v := c.productID
				return &v
			}
		}
	}
	if title != "" {
		lowerTitle := strings.ToLower(title)
		for _, c := range candidates {
			if strings.Contains(lowerTitle, c.lowerKeyword) {
				v := c.productID
				return &v
			}
		}
	}
	return nil
}

// MatchSpecMappingStrictSpec matches `skuSpec` ONLY (ignoring `itemTitle`).
// Used when an order already carries a default item-level product_id and we only want
// an explicit `sku_spec` keyword match to override that item-level default.
func MatchSpecMappingStrictSpec(ctx context.Context, store *db.Store, accountID int64, platformItemID, skuSpec string) *int64 {
	spec := strings.TrimSpace(skuSpec)
	if spec == "" {
		return nil
	}
	candidates := loadActiveSpecCandidates(ctx, store, accountID, platformItemID)
	if len(candidates) == 0 {
		return nil
	}
	lowerSpec := strings.ToLower(spec)
	for _, c := range candidates {
		if strings.Contains(lowerSpec, c.lowerKeyword) {
			v := c.productID
			return &v
		}
	}
	return nil
}

// FormatDeliveredItems formats 1 or N delivered card-keys/credentials cleanly:
// - qty == 1: exact single code/content without numbering prefix
// - qty > 1: numbered list ("1. code1\n2. code2") for single-line items, or section headers for multi-line credentials.
func FormatDeliveredItems(items []string) string {
	cleaned := make([]string, 0, len(items))
	hasMultiLine := false
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.Contains(s, "\n") {
			hasMultiLine = true
		}
		cleaned = append(cleaned, s)
	}
	if len(cleaned) == 0 {
		return ""
	}
	if len(cleaned) == 1 {
		return cleaned[0]
	}
	var b strings.Builder
	for i, item := range cleaned {
		if i > 0 {
			if hasMultiLine {
				b.WriteString("\n\n")
			} else {
				b.WriteByte('\n')
			}
		}
		if hasMultiLine {
			fmt.Fprintf(&b, "【第 %d 件】\n%s", i+1, item)
		} else {
			fmt.Fprintf(&b, "%d. %s", i+1, item)
		}
	}
	return b.String()
}

var contentSlotTokens = []string{
	"{{codes}}",
	"{{code}}",
	"{{content}}",
	"{{delivered}}",
	"{{card}}",
	"{codes}",
	"{code}",
	"{content}",
	"{delivered}",
	"{card}",
}

// replaceContentSlot replaces a content placeholder token. When multiItem is true and
// the token appears inline after non-whitespace characters on the same line (e.g. "激活码：{{code}}"),
// a leading newline is inserted before the numbered list so single-item templates remain readable.
func replaceContentSlot(src, token, formatted string, multiItem bool) string {
	if !strings.Contains(src, token) {
		return src
	}
	if !multiItem || formatted == "" || !strings.Contains(formatted, "\n") {
		return strings.ReplaceAll(src, token, formatted)
	}
	var out strings.Builder
	rem := src
	for {
		idx := strings.Index(rem, token)
		if idx < 0 {
			out.WriteString(rem)
			break
		}
		prefix := rem[:idx]
		out.WriteString(prefix)
		needLeadingNL := false
		if len(prefix) > 0 && !strings.HasSuffix(prefix, "\n") {
			lastNL := strings.LastIndexByte(prefix, '\n')
			linePrefix := prefix[lastNL+1:]
			if strings.TrimSpace(linePrefix) != "" {
				needLeadingNL = true
			}
		}
		if needLeadingNL {
			out.WriteByte('\n')
		}
		out.WriteString(formatted)
		rem = rem[idx+len(token):]
	}
	return out.String()
}

// RenderMultiDeliveryTemplate renders product.DeliveryTemplate for 1 or N delivered items,
// supporting {{codes}}, {{code}}, {codes}, {code}, {content}, {delivered}, {card}, and {sku_spec}.
func RenderMultiDeliveryTemplate(tmpl string, items []string, order *db.Order, product *db.Product, skuSpec string) string {
	formatted := FormatDeliveredItems(items)
	t := strings.TrimSpace(tmpl)
	if t == "" {
		return formatted
	}

	var (
		orderNo   string
		buyerID   string
		itemID    string
		itemTitle string
		amountCNY float64
		qty       = 1
	)
	if order != nil {
		orderNo = order.OrderNo
		buyerID = order.BuyerID
		itemID = order.ItemID
		itemTitle = order.ItemTitle
		amountCNY = order.Amount
		if order.Quantity > 1 {
			qty = order.Quantity
		}
	}
	if len(items) > qty {
		qty = len(items)
	}

	prodName := ""
	skuCode := ""
	mode := ""
	if product != nil {
		prodName = product.Name
		skuCode = product.SKUCode
		mode = strings.ToLower(strings.TrimSpace(product.DeliveryMode))
		if itemTitle == "" {
			itemTitle = product.Name
		}
	}

	hasSlot := false
	for _, tok := range contentSlotTokens {
		if strings.Contains(t, tok) {
			hasSlot = true
			break
		}
	}

	multiItem := len(items) > 1 || (len(items) == 1 && qty > 1 && strings.Contains(formatted, "\n"))
	rendered := t
	for _, tok := range contentSlotTokens {
		rendered = replaceContentSlot(rendered, tok, formatted, multiItem)
	}

	metaReplacements := [][2]string{
		{"{{order_no}}", orderNo},
		{"{{order_id}}", orderNo},
		{"{{buyer_id}}", buyerID},
		{"{{item_id}}", itemID},
		{"{{item_title}}", itemTitle},
		{"{{amount_cny}}", fmt.Sprintf("%.2f", amountCNY)},
		{"{{quantity}}", fmt.Sprintf("%d", qty)},
		{"{{product_name}}", prodName},
		{"{{sku_code}}", skuCode},
		{"{{sku_spec}}", skuSpec},
		{"{order_no}", orderNo},
		{"{order_id}", orderNo},
		{"{buyer_id}", buyerID},
		{"{item_id}", itemID},
		{"{item_title}", itemTitle},
		{"{amount_cny}", fmt.Sprintf("%.2f", amountCNY)},
		{"{quantity}", fmt.Sprintf("%d", qty)},
		{"{product_name}", prodName},
		{"{sku_code}", skuCode},
		{"{sku_spec}", skuSpec},
	}
	for _, kv := range metaReplacements {
		rendered = strings.ReplaceAll(rendered, kv[0], kv[1])
	}

	if formatted != "" && !hasSlot && (mode == "stock" || mode == "webhook" || mode == "supplier") {
		rendered = rendered + "\n" + formatted
	}
	return strings.TrimSpace(rendered)
}
