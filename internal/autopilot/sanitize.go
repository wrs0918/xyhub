package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
)

var (
	// Strip full http(s) URLs, www.* URLs, and common bare cloud-drive links.
	urlRe = regexp.MustCompile(`(?i)(?:https?://\S+|www\.[a-z0-9.-]+\.[a-z]{2,}\S*)`)
	cloudDriveBareRe = regexp.MustCompile(`(?i)\b(?:drive\.google\.com|docs\.google\.com|pan\.baidu\.com|yun\.baidu\.com|pan\.quark\.cn|aliyundrive\.com|alipan\.com|123pan\.com|lanzou[a-z]*\.com|mega\.nz|dropbox\.com|t\.me)/\S*`)
	emailRe = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	contactLabelRe = regexp.MustCompile(`(?i)(?:微\s*信\s*号?|V\s*信\s*号?|VX\s*号?|WeChat|QQ\s*号?|扣扣|加\s*V|联系\s*电话|手\s*机\s*号?)\s*[:：\-]?\s*[A-Za-z0-9_\-]{4,}`)
	mobileCNRe = regexp.MustCompile(`(?:^|[^0-9])(1[3-9]\d{9})(?:$|[^0-9])`)
	// Drop lines whose label becomes dangling after stripping a link (e.g. "How to login Video :").
	danglingLabelLineRe = regexp.MustCompile(`(?i)^[^\n]{0,40}(?:video|link|url|教程|链接|地址|网盘|云盘|登录视频|查看|下载)\s*[:：]?\s*$`)
	multiSpaceRe = regexp.MustCompile(`[ \t]{2,}`)
)

// SanitizeListingText strips external URLs (including Google Drive and cloud drives),
// email addresses, QQ/WeChat-style contact info, and mainland mobile numbers from
// listing titles or descriptions before compliance re-scanning and publishing.
func SanitizeListingText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	s = urlRe.ReplaceAllString(s, "")
	s = cloudDriveBareRe.ReplaceAllString(s, "")
	s = emailRe.ReplaceAllString(s, "")
	s = contactLabelRe.ReplaceAllString(s, "")
	s = mobileCNRe.ReplaceAllStringFunc(s, func(m string) string {
		// Preserve non-digit prefix/suffix while removing the 11-digit phone number.
		digits := regexp.MustCompile(`1[3-9]\d{9}`)
		return digits.ReplaceAllString(m, "")
	})

	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	prevEmpty := true
	for _, line := range lines {
		l := strings.TrimSpace(multiSpaceRe.ReplaceAllString(line, " "))
		// Trim stray trailing colon/punctuation left behind by stripped URLs.
		if danglingLabelLineRe.MatchString(l) && strings.ContainsAny(l, ":：") {
			continue
		}
		if l == "" {
			if prevEmpty {
				continue
			}
			prevEmpty = true
			cleaned = append(cleaned, "")
			continue
		}
		prevEmpty = false
		cleaned = append(cleaned, l)
	}
	return strings.TrimSpace(strings.Join(cleaned, "\n"))
}

// ReevaluateExistingCompliance re-scans all existing `candidate` and `rejected` rows in
// `opportunity_pool` against the latest compliance rules (without touching `blacklisted`,
// `listed`, or `probation`). Any row newly matching a block rule is downgraded to
// status='rejected', compliance_status='block', score=0 with a clear reason.
func ReevaluateExistingCompliance(ctx context.Context, store *db.Store, scanFn ComplianceScanner) (int, error) {
	if store == nil || store.DB == nil {
		return 0, fmt.Errorf("store is nil")
	}
	if scanFn == nil {
		scanFn = func(c context.Context, title, desc string) (compliance.ScanResult, error) {
			return compliance.ScanContentWithStore(c, store, title, desc)
		}
	}
	type oppText struct {
		id            int64
		title         string
		description   string
		status        string
		compStatus    string
		breakdownJSON string
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, COALESCE(title, ''), COALESCE(description, ''), status, COALESCE(compliance_status, ''), COALESCE(score_breakdown_json, '{}')
		FROM opportunity_pool
		WHERE status IN ('candidate', 'rejected')
	`)
	if err != nil {
		return 0, fmt.Errorf("query opportunity_pool for compliance re-eval: %w", err)
	}
	var list []oppText
	for rows.Next() {
		var r oppText
		if scanErr := rows.Scan(&r.id, &r.title, &r.description, &r.status, &r.compStatus, &r.breakdownJSON); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan opportunity_pool for compliance re-eval: %w", scanErr)
		}
		list = append(list, r)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate opportunity_pool for compliance re-eval: %w", rErr)
	}
	_ = rows.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	newlyBlocked := 0
	for _, item := range list {
		scanRes, sErr := scanFn(ctx, item.title, item.description)
		if sErr != nil {
			scanRes = compliance.ScanContent(item.title, item.description)
		}
		if scanRes.Passed && scanRes.Verdict != compliance.VerdictBlock {
			continue
		}
		term := "红线或站外引流词"
		if len(scanRes.Hits) > 0 && strings.TrimSpace(scanRes.Hits[0].Term) != "" {
			term = "违禁词「" + strings.TrimSpace(scanRes.Hits[0].Term) + "」"
		}
		reason := "合规预检未通过：命中" + term
		bdJSON := item.breakdownJSON
		var bd ScoreBreakdown
		if json.Unmarshal([]byte(item.breakdownJSON), &bd) == nil {
			bd.ComplianceVerdict = compliance.VerdictBlock
			bd.ComplianceScore = 0
			bd.HardGateFailed = "compliance_block"
			bd.TotalScore = 0
			if b, mErr := json.Marshal(bd); mErr == nil {
				bdJSON = string(b)
			}
		}
		if item.compStatus == compliance.VerdictBlock && item.status == StatusRejected {
			continue
		}
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = 'rejected',
			    compliance_status = 'block',
			    score = 0,
			    score_breakdown_json = ?,
			    reject_reason = ?,
			    updated_at = ?
			WHERE id = ?
		`, bdJSON, reason, nowStr, item.id); uErr != nil {
			return newlyBlocked, fmt.Errorf("update compliance-blocked opp %d: %w", item.id, uErr)
		}
		newlyBlocked++
	}
	return newlyBlocked, nil
}
