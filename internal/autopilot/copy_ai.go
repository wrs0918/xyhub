package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// StyleReference holds a sanitized Chinese preset snippet used as a Few-Shot style guide.
type StyleReference struct {
	Title       string
	Description string
}

// CopyGeneratorFunc generates a structured Chinese Xianyu title & description from
// upstream product details, optional extracted link tutorial text, and style references.
type CopyGeneratorFunc func(ctx context.Context, cfg xianyu.AIConfig, opp opportunityRow, extraContext string, styleRefs []StyleReference) (title string, desc string, err error)

// loadStyleReferenceTemplates returns up to 2 high-quality Chinese `is_preset=1` listing
// templates to guide AI output toward the seller's established Xianyu listing style.
func loadStyleReferenceTemplates(ctx context.Context, store *db.Store, excludeProductID int64) []StyleReference {
	if store == nil || store.Reader() == nil {
		return nil
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT COALESCE(product_id, 0), COALESCE(title, ''), COALESCE(description, '')
		FROM listings
		WHERE is_preset = 1
		  AND LOWER(status) = 'preset'
		  AND TRIM(title) != ''
		  AND TRIM(description) != ''
		ORDER BY id ASC
		LIMIT 12
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var refs []StyleReference
	for rows.Next() {
		var (
			pid   int64
			title string
			desc  string
		)
		if rows.Scan(&pid, &title, &desc) != nil {
			continue
		}
		if excludeProductID > 0 && pid == excludeProductID {
			continue
		}
		cleanTitle := truncateRunes(SanitizeListingText(title), 40)
		cleanDesc := truncateRunes(SanitizeListingText(desc), 420)
		if countHanRunes(cleanTitle) < 4 || countHanRunes(cleanDesc) < 20 {
			continue
		}
		refs = append(refs, StyleReference{Title: cleanTitle, Description: cleanDesc})
		if len(refs) >= 2 {
			break
		}
	}
	return refs
}

// GenerateStyledChineseListing invokes the configured AI model to produce a natural,
// compliant, seller-style Chinese Xianyu title & description. Returns an explicit error
// if AI is unconfigured, fails, returns invalid JSON, or still outputs excessive English.
func GenerateStyledChineseListing(
	ctx context.Context,
	cfg xianyu.AIConfig,
	opp opportunityRow,
	extraContext string,
	styleRefs []StyleReference,
) (string, string, error) {
	if !cfg.IsConfigured() && cfg.HTTPClient == nil {
		return "", "", errors.New("AI 文案接口未配置（ai_base_url / ai_api_key / ai_model）")
	}

	var styleBlock strings.Builder
	if len(styleRefs) > 0 {
		styleBlock.WriteString("请严格模仿以下本店已有中文商品模板的排版结构、分段节奏、语气与信息密度（但严禁照搬模板里的具体品牌名/商品名/价格）：\n")
		for idx, ref := range styleRefs {
			styleBlock.WriteString(fmt.Sprintf("--- 风格参考 %d ---\n标题：%s\n详情：\n%s\n", idx+1, ref.Title, ref.Description))
		}
	} else {
		styleBlock.WriteString("详情请采用清晰的中文结构化模块：【核心权益】【适用人群】【发货与激活步骤】【质保说明与注意事项】。\n")
	}

	sysPrompt := "你是闲鱼资深虚拟数字商品运营文案专家。请将上游英文/简略商品信息改写成自然、地道、吸引人的**简体中文**闲鱼商品标题和详情页。\n" +
		"硬性要求：\n" +
		"1. 全程使用自然简体中文（仅保留 Udemy/Notion/Figma/Adobe/AI 等通用品牌名或必要规格缩写，严禁大段未翻译英文）。\n" +
		"2. 标题严格不超过 30 个字，核心搜索词前置，突出周期与核心卖点。\n" +
		"3. 若补充上下文中含使用/激活教程，请提炼为纯中文的「使用/激活步骤」或「补充说明」融入详情页。\n" +
		"4. 严禁包含任何网址、URL、域名、网盘链接、邮箱、微信/VX/QQ/手机号等站外联系方式。\n" +
		"5. 严禁编造官方授权或虚假销量，严禁出现代理/VPN/破解/盗版等红线词。\n" +
		`6. 仅返回合法 JSON：{"title":"中文标题","description":"中文结构化详情"}，不要代码块或额外说明。`

	cleanTitle := SanitizeListingText(opp.title)
	cleanDesc := SanitizeListingText(opp.description)
	var userPrompt strings.Builder
	userPrompt.WriteString(styleBlock.String())
	userPrompt.WriteString(fmt.Sprintf("\n--- 待上架上游商品信息 ---\n商品名称：%s\n预计售价：%.2f 元\n商品说明：%s\n",
		cleanTitle, opp.suggestedPriceCNY, truncateRunes(cleanDesc, 1200)))
	if ec := strings.TrimSpace(SanitizeListingText(extraContext)); ec != "" {
		userPrompt.WriteString("\n--- 从外链提取的教程/补充正文（请翻译整理成中文步骤，勿保留原链接）---\n")
		userPrompt.WriteString(truncateRunes(ec, 1800))
		userPrompt.WriteString("\n")
	}

	raw, err := xianyu.CallChatCompletion(ctx, cfg, []xianyu.LLMChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt.String()},
	}, 0.45, 1600, true)
	if err != nil {
		slog.Warn("autolist AI styled Chinese copy generation failed", "opp_id", opp.id, "title", opp.title, "error", err)
		return "", "", fmt.Errorf("AI 生成中文详情失败: %w", err)
	}

	cleaned := stripJSONFences(raw)
	var parsed struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if jErr := json.Unmarshal([]byte(cleaned), &parsed); jErr != nil {
		slog.Warn("autolist AI copy JSON parse failed", "opp_id", opp.id, "error", jErr)
		return "", "", fmt.Errorf("AI 未返回有效 JSON 商品文案: %w", jErr)
	}
	title := truncateRunes(SanitizeListingText(strings.TrimSpace(parsed.Title)), 30)
	desc := SanitizeListingText(strings.TrimSpace(parsed.Description))
	if title == "" || desc == "" {
		return "", "", errors.New("AI 返回的中文标题或详情为空")
	}
	if HasExcessiveUntranslatedEnglish(title, desc) {
		return "", "", errors.New("AI 生成文案仍含大段未翻译英文，已拒绝上架")
	}
	return title, desc, nil
}

func stripJSONFences(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	return s
}
