package xianyu

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// DefaultRemovedItemReason is stored when an online/auditing item vanishes from a complete sync.
const DefaultRemovedItemReason = "闲鱼在售列表中消失（非本系统删除）"

// MaxRemovedItemProbesPerSync caps how many vanished items are probed via detail API per sync.
const MaxRemovedItemProbesPerSync = 5

// RemovedItemAppealHint tells sellers where to check official penalty records and appeal.
const RemovedItemAppealHint = "如为违规处罚，请在闲鱼 App『我的→设置/客服→违规记录/申诉』查看与申诉"

// GetItemDetailForProbe is a package-level hook so tests can stub read-only item detail probing.
var GetItemDetailForProbe = GetItemDetail

var suspectedViolationKeywords = []string{
	"违规", "违禁", "处罚", "屏蔽", "涉嫌", "审核不通过", "删除", "下架处理", "封禁", "驳回", "未通过",
}

func extractRemovedDetailText(snap map[string]any, item *SellerItem) string {
	var parts []string
	seen := map[string]bool{}
	appendPart := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		parts = append(parts, s)
	}
	if snap != nil {
		for _, k := range []string{
			"violationReason", "auditDesc", "rejectReason", "downShelfReason",
			"itemStatusDesc", "statusText", "subStatusDesc", "headTitle", "remindText",
		} {
			appendPart(asString(snap[k]))
		}
		for _, nestedKey := range []string{"statusBar", "tipInfo", "auditInfo"} {
			if nm := asMap(snap[nestedKey]); nm != nil {
				for _, field := range []string{"text", "content", "title", "desc"} {
					appendPart(asString(nm[field]))
				}
			}
		}
	}
	if len(parts) == 0 && item != nil && item.Status != "" {
		appendPart(item.Status)
	}
	return strings.Join(parts, "；")
}

// InvestigateRemovedItem probes a removed item's read-only detail endpoint, updates
// platform_items.removed_reason and removed_suspected_violation, and mirrors the
// reason onto opportunity_pool.violation_reason if empty (without blacklisting).
func InvestigateRemovedItem(
	ctx context.Context,
	store *db.Store,
	accountDBID int64,
	cookie, itemID string,
	opts *MTOPOptions,
) (reason string, suspected bool) {
	return investigateRemovedItem(ctx, store, accountDBID, cookie, itemID, "", opts)
}

func investigateRemovedItem(
	ctx context.Context,
	store *db.Store,
	accountDBID int64,
	cookie, itemID, prevStatus string,
	opts *MTOPOptions,
) (reason string, suspected bool) {
	cleanID := strings.TrimSpace(itemID)
	if cleanID == "" {
		return DefaultRemovedItemReason, false
	}

	wasOnline := strings.EqualFold(strings.TrimSpace(prevStatus), "online")
	if store != nil && store.Reader() != nil && prevStatus == "" {
		var removedAt sql.NullString
		var existingReason string
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT removed_at, COALESCE(removed_reason, '')
			FROM platform_items WHERE account_id = ? AND item_id = ?
		`, accountDBID, cleanID).Scan(&removedAt, &existingReason); err == nil {
			if removedAt.Valid && strings.TrimSpace(removedAt.String) != "" {
				wasOnline = true
			} else if strings.Contains(existingReason, "在售") {
				wasOnline = true
			}
		}
	}

	probeFn := GetItemDetailForProbe
	if probeFn == nil {
		probeFn = GetItemDetail
	}
	detail := probeFn(ctx, cookie, cleanID, opts)

	if detail != nil && detail.Success {
		desc := extractRemovedDetailText(detail.Snapshot, detail.Item)
		if desc != "" {
			reason = "详情返回：" + truncateRunes(desc, 220)
			suspected = containsAny(desc, suspectedViolationKeywords)
		} else {
			reason = "商品详情仍可读取（可能已转草稿、隐藏或被限制展示）"
			suspected = false
		}
		if detail.Message != "" && detail.Message != "ok" && containsAny(detail.Message, suspectedViolationKeywords) {
			if desc == "" {
				reason = "详情返回：" + truncateRunes(detail.Message, 220)
			}
			suspected = true
		}
	} else {
		msg := ""
		if detail != nil {
			msg = strings.TrimSpace(detail.Message)
		}
		if msg == "" {
			msg = "无法读取商品详情（未返回有效数据）"
		}
		reason = "详情探测失败：" + truncateRunes(msg, 220)
		if containsAny(msg, suspectedViolationKeywords) || wasOnline {
			suspected = true
		}
	}

	if store != nil && store.DB != nil {
		nowStr := db.FormatUTCTime(db.NowUTC())
		flag := 0
		if suspected {
			flag = 1
		}
		if _, err := store.DB.ExecContext(ctx, `
			UPDATE platform_items
			SET removed_at = COALESCE(removed_at, ?),
			    removed_reason = ?,
			    removed_suspected_violation = ?,
			    updated_at = ?
			WHERE account_id = ? AND item_id = ?
		`, nowStr, reason, flag, nowStr, accountDBID, cleanID); err != nil {
			slog.Warn("update removed item probe result failed", "account_id", accountDBID, "item_id", cleanID, "error", err)
		}

		// Record the reason onto opportunity_pool if linked and still empty. Do NOT auto-blacklist.
		if _, err := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET violation_reason = ?, updated_at = ?
			WHERE listed_item_id = ? AND TRIM(COALESCE(violation_reason, '')) = ''
		`, reason, nowStr, cleanID); err != nil && !isMissingTableErr(err) {
			slog.Warn("update opportunity_pool violation_reason failed", "item_id", cleanID, "error", err)
		}

		status := "success"
		if suspected {
			status = "failed"
		}
		_ = store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:    "item_removed_probe",
			AccountID:   accountDBID,
			TargetID:    cleanID,
			TargetTitle: "",
			Status:      status,
			Message:     reason,
		})
	}

	return reason, suspected
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") || strings.Contains(msg, "doesn't exist")
}

// ProbeRemovedItemsAndBuildAlert probes up to MaxRemovedItemProbesPerSync removed items,
// deduplicates alerts via settings key item_removed_alerted_<itemID>, and returns a single
// formatted notification payload when at least one unalerted item is found.
func ProbeRemovedItemsAndBuildAlert(
	ctx context.Context,
	store *db.Store,
	guard *RiskGuard,
	accountDBID int64,
	items []RemovedItem,
) (alertTitle string, alertBody string, alertCount int) {
	if store == nil || store.DB == nil || len(items) == 0 {
		return "", "", 0
	}
	var rawCookie string
	if err := store.Reader().QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE id = ?`, accountDBID).Scan(&rawCookie); err != nil {
		slog.Warn("load cookie for removed item probe failed", "account_id", accountDBID, "error", err)
		return "", "", 0
	}
	cookie, err := store.OpenCookie(rawCookie)
	if err != nil {
		slog.Warn("decrypt cookie for removed item probe failed", "account_id", accountDBID, "error", err)
		return "", "", 0
	}

	opts := &MTOPOptions{
		OnCookieUpdate: MakeCookieUpdater(store, accountDBID),
		RiskGuard:      guard,
		AccountDBID:    accountDBID,
		IsWrite:        false,
	}

	type probedLine struct {
		item      RemovedItem
		reason    string
		suspected bool
	}
	var newlyAlerted []probedLine
	limit := len(items)
	if limit > MaxRemovedItemProbesPerSync {
		limit = MaxRemovedItemProbesPerSync
	}
	for i := 0; i < limit; i++ {
		if ctx.Err() != nil {
			break
		}
		it := items[i]
		if guard != nil {
			if rlErr := guard.EnforceAccountRateLimit(ctx, accountDBID, 2*time.Second); rlErr != nil {
				slog.Warn("rate limit skipped removed item probe", "account_id", accountDBID, "item_id", it.ItemID, "error", rlErr)
				break
			}
		}
		reason, suspected := investigateRemovedItem(ctx, store, accountDBID, cookie, it.ItemID, it.PrevStatus, opts)
		dedupKey := "item_removed_alerted_" + strings.TrimSpace(it.ItemID)
		if _, found, _ := store.GetSetting(ctx, dedupKey, ""); !found {
			_ = store.SetSetting(ctx, dedupKey, "1")
			newlyAlerted = append(newlyAlerted, probedLine{item: it, reason: reason, suspected: suspected})
		}
	}

	if len(newlyAlerted) == 0 {
		return "", "", 0
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("**检测到 %d 件闲鱼商品从在售列表消失（账号 #%d）**\n", len(newlyAlerted), accountDBID))
	for _, p := range newlyAlerted {
		tag := "已移除"
		if p.suspected {
			tag = "疑似违规"
		}
		title := strings.TrimSpace(p.item.Title)
		if title == "" {
			title = p.item.ItemID
		}
		sb.WriteString(fmt.Sprintf("- [%s] `%s` %s：%s\n", tag, p.item.ItemID, title, p.reason))
	}
	sb.WriteString("\n" + RemovedItemAppealHint)
	return "闲鱼商品被平台移除", sb.String(), len(newlyAlerted)
}
