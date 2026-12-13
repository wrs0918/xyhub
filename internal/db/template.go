package db

import (
	"fmt"
	"strings"
)

// OrderTemplateVars carries canonical order/product metadata for buyer-facing
// message templates across delivery rules, dry-run previews, confirm-receipt nudges,
// and automatic rating templates.
type OrderTemplateVars struct {
	OrderNo     string
	BuyerID     string
	BuyerNick   string
	ItemID      string
	ItemTitle   string
	AmountCNY   float64
	Quantity    int
	ProductName string
	SKUCode     string
	SKUSpec     string
}

// ResolveBuyerNick returns the buyer's nickname, falling back to BuyerID and finally "亲".
func ResolveBuyerNick(buyerNick, buyerID string) string {
	if nick := strings.TrimSpace(buyerNick); nick != "" {
		return nick
	}
	if bid := strings.TrimSpace(buyerID); bid != "" {
		return bid
	}
	return "亲"
}

// RenderOrderPlaceholders expands metadata placeholders ({{buyer_nick}}, {buyer_nick},
// {{order_no}}, {order_no}, {{item_title}}, {{product_name}}, {{quantity}}, {{sku_spec}}, etc.)
// consistently across delivery, dry-run, nudge, and auto-rate templates.
func RenderOrderPlaceholders(src string, vars OrderTemplateVars) string {
	if !strings.Contains(src, "{") {
		return src
	}
	qty := vars.Quantity
	if qty < 1 {
		qty = 1
	}
	buyerNick := ResolveBuyerNick(vars.BuyerNick, vars.BuyerID)
	itemTitle := strings.TrimSpace(vars.ItemTitle)
	if itemTitle == "" {
		itemTitle = strings.TrimSpace(vars.ProductName)
	}
	amtStr := fmt.Sprintf("%.2f", vars.AmountCNY)
	qtyStr := fmt.Sprintf("%d", qty)

	replacements := [][2]string{
		{"{{buyer_nick}}", buyerNick},
		{"{{buyer_name}}", buyerNick},
		{"{{order_no}}", vars.OrderNo},
		{"{{order_id}}", vars.OrderNo},
		{"{{buyer_id}}", vars.BuyerID},
		{"{{item_id}}", vars.ItemID},
		{"{{item_title}}", itemTitle},
		{"{{amount_cny}}", amtStr},
		{"{{quantity}}", qtyStr},
		{"{{product_name}}", vars.ProductName},
		{"{{sku_code}}", vars.SKUCode},
		{"{{sku_spec}}", vars.SKUSpec},
		{"{buyer_nick}", buyerNick},
		{"{buyer_name}", buyerNick},
		{"{order_no}", vars.OrderNo},
		{"{order_id}", vars.OrderNo},
		{"{buyer_id}", vars.BuyerID},
		{"{item_id}", vars.ItemID},
		{"{item_title}", itemTitle},
		{"{amount_cny}", amtStr},
		{"{quantity}", qtyStr},
		{"{product_name}", vars.ProductName},
		{"{sku_code}", vars.SKUCode},
		{"{sku_spec}", vars.SKUSpec},
	}

	rendered := src
	for _, kv := range replacements {
		if strings.Contains(rendered, kv[0]) {
			rendered = strings.ReplaceAll(rendered, kv[0], kv[1])
		}
	}
	return rendered
}
