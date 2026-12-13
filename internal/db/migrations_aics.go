package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	aicsMigratedDBs sync.Map // map[*sql.DB]struct{}
	aicsMigrateMu   sync.Mutex
)

// legacyDefaultAICSSystemPromptV1 is the previous built-in prompt, kept so
// EnsureAICSMigrations can transparently upgrade unmodified default settings.
const legacyDefaultAICSSystemPromptV1 = "你是闲鱼数字商品店铺的智能客服助手。请用礼貌、自然、简洁的中文在闲鱼站内回复买家咨询（一般控制在 1~3 句话）。" +
	"严格遵守以下原则：1）仅基于提供的商品公开信息与库存状态如实作答，切勿编造虚假权益或承诺；" +
	"2）严禁引导站外交易或提供微信、QQ、手机号、外部网址等联系方式；" +
	"3）严禁泄露任何内部成本、货源信息或卡密内容；" +
	"4）若买家议价，必须严格遵守系统给定的议价底线价格，绝不报出或同意低于底线的价格。"

// DefaultAICSSystemPrompt is the built-in system prompt seeded for AI Smart Customer Service.
const DefaultAICSSystemPrompt = "你是闲鱼数字商品店铺的智能客服助手。请用礼貌、自然、简洁的中文在闲鱼站内回复买家（一般 1~3 句话）。" +
	"严格遵守：1）仅基于提供的商品公开信息与库存状态如实作答，不编造权益或承诺；" +
	"2）严禁引导站外交易或提供微信、QQ、手机号、外部网址等联系方式；" +
	"3）严禁泄露内部成本、货源信息或卡密内容；" +
	"4）本店默认实价不议价：买家砍价时先礼貌婉拒，用“拍下自动秒发、站内交易有保障、售后有保障”等价值说服，绝不主动提出降价、抹零或赠品；" +
	"如系统允许让价，也只能在买家坚持后小幅让利，且绝不低于系统给定的底线价格。"

var defaultAICSSettings = []struct {
	key string
	val string
}{
	{key: "ai_enabled", val: "true"},
	{key: "ai_cs_enabled", val: "false"},
	{key: "ai_cs_system_prompt", val: DefaultAICSSystemPrompt},
	{key: "ai_cs_bargain_enabled", val: "false"},
	{key: "ai_cs_takeover_pause_minutes", val: "30"},
	{key: "ai_cs_rate_limit_per_min", val: "6"},
}

// EnsureAICSMigrations idempotently adds AI Smart Customer Service schema columns,
// indexes, and default settings:
//   - chat_conversations.ai_paused_until DATETIME
//   - products.min_price_cny REAL NOT NULL DEFAULT 0
//   - default AI CS settings in settings table
func EnsureAICSMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := aicsMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	aicsMigrateMu.Lock()
	defer aicsMigrateMu.Unlock()
	if _, ok := aicsMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	readyCount := 0
	if cols, err := tableColumns(ctx, sqlDB, "chat_conversations"); err != nil {
		return fmt.Errorf("inspect chat_conversations: %w", err)
	} else if len(cols) > 0 {
		readyCount++
		if _, ok := cols["ai_paused_until"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE chat_conversations ADD COLUMN ai_paused_until DATETIME`); err != nil {
				return fmt.Errorf("alter chat_conversations.ai_paused_until: %w", err)
			}
		}
		if _, err := sqlDB.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ix_chat_conversations_ai_paused ON chat_conversations (account_id, conversation_id, ai_paused_until)`); err != nil {
			return fmt.Errorf("create ix_chat_conversations_ai_paused: %w", err)
		}
	}

	if cols, err := tableColumns(ctx, sqlDB, "products"); err != nil {
		return fmt.Errorf("inspect products: %w", err)
	} else if len(cols) > 0 {
		readyCount++
		if _, ok := cols["min_price_cny"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE products ADD COLUMN min_price_cny REAL NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("alter products.min_price_cny: %w", err)
			}
		}
	}

	if cols, err := tableColumns(ctx, sqlDB, "settings"); err != nil {
		return fmt.Errorf("inspect settings: %w", err)
	} else if len(cols) > 0 {
		readyCount++
		if _, err := sqlDB.ExecContext(ctx, `
			INSERT OR IGNORE INTO settings (key, value)
			SELECT 'ai_cs_bargain_enabled',
			       CASE WHEN CAST(COALESCE((SELECT value FROM settings WHERE key='ai_cs_max_discount_pct'),'0') AS REAL) > 0 THEN 'true' ELSE 'false' END
		`); err != nil {
			return fmt.Errorf("migrate ai_cs_bargain_enabled: %w", err)
		}
		for _, kv := range defaultAICSSettings {
			if _, err := sqlDB.ExecContext(ctx, `INSERT OR IGNORE INTO settings (key, value) VALUES (?, ?)`, kv.key, kv.val); err != nil {
				return fmt.Errorf("seed setting %s: %w", kv.key, err)
			}
		}
		// Upgrade unmodified v1 default system prompt to the stricter no-bargain-first prompt.
		if _, err := sqlDB.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'ai_cs_system_prompt' AND value = ?`, DefaultAICSSystemPrompt, legacyDefaultAICSSystemPromptV1); err != nil {
			return fmt.Errorf("upgrade default ai_cs_system_prompt: %w", err)
		}
	}

	if readyCount == 3 {
		aicsMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
