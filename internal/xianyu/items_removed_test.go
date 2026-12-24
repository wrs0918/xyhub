package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

type removedTestRoundTrip func(*http.Request) (*http.Response, error)

func (f removedTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func removedJSONResp(body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestSyncAccountItems_RemovedFlowAndReappearClearsFields(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-rm', 'RmShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Seed 3 local items: online, auditing, offline.
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES
			(?, 'it-online', 'Online Item', 19.9, 'online', ?, ?),
			(?, 'it-audit', 'Audit Item', 29.9, 'auditing', ?, ?),
			(?, 'it-offline', 'Offline Item', 39.9, 'offline', ?, ?)
	`, accID, nowStr, nowStr, accID, nowStr, nowStr, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert items: %v", err)
	}

	// First sync: empty complete list -> all 3 become deleted, but ONLY online/auditing appear in RemovedItems!
	emptyClient := &http.Client{
		Transport: removedTestRoundTrip(func(r *http.Request) (*http.Response, error) {
			return removedJSONResp(map[string]any{
				"ret":  []string{"SUCCESS::调用成功"},
				"data": map[string]any{"cardList": []any{}, "hasNextPage": false, "nextPage": false},
			}), nil
		}),
	}
	syncRes, err := SyncAccountItems(ctx, store, nil, accID, "all", 2, &MTOPOptions{HTTPClient: emptyClient})
	if err != nil || !syncRes.OK {
		t.Fatalf("SyncAccountItems #1 failed: res=%+v err=%v", syncRes, err)
	}
	if syncRes.Deleted != 3 {
		t.Fatalf("expected deleted=3, got %d", syncRes.Deleted)
	}
	if len(syncRes.RemovedItems) != 2 {
		t.Fatalf("expected 2 RemovedItems (online+auditing only), got %+v", syncRes.RemovedItems)
	}
	gotIDs := map[string]bool{}
	for _, ri := range syncRes.RemovedItems {
		gotIDs[ri.ItemID] = true
	}
	if !gotIDs["it-online"] || !gotIDs["it-audit"] || gotIDs["it-offline"] {
		t.Fatalf("unexpected RemovedItems set: %+v", syncRes.RemovedItems)
	}

	var offReason string
	var offRemovedAt *string
	_ = store.Reader().QueryRowContext(ctx, `SELECT removed_at, removed_reason FROM platform_items WHERE item_id = 'it-offline'`).Scan(&offRemovedAt, &offReason)
	if offRemovedAt != nil || offReason != "" {
		t.Fatalf("offline item should not have removed_at/removed_reason set, got %v %q", offRemovedAt, offReason)
	}

	// Mark it-online as suspected violation, then make it reappear in sync -> fields MUST clear and status restored.
	_, _ = store.DB.ExecContext(ctx, `
		UPDATE platform_items SET removed_suspected_violation = 1, removed_reason = '违规屏蔽' WHERE item_id = 'it-online'
	`)
	reappearClient := &http.Client{
		Transport: removedTestRoundTrip(func(r *http.Request) (*http.Response, error) {
			urlStr := r.URL.String()
			if strings.Contains(urlStr, "publish.items") || strings.Contains(urlStr, "xyh.item.list") {
				return removedJSONResp(map[string]any{
					"ret": []string{"SUCCESS::调用成功"},
					"data": map[string]any{
						"cardList": []any{
							map[string]any{
								"cardData": map[string]any{
									"id":         "it-online",
									"title":      "Online Item",
									"priceInfo":  map[string]any{"price": "19.90"},
									"itemStatus": "0",
								},
							},
						},
						"hasNextPage": false,
						"nextPage":    false,
					},
				}), nil
			}
			return removedJSONResp(map[string]any{
				"ret":  []string{"SUCCESS::调用成功"},
				"data": map[string]any{"cardList": []any{}, "hasNextPage": false, "nextPage": false},
			}), nil
		}),
	}
	syncRes2, err := SyncAccountItems(ctx, store, nil, accID, "all", 2, &MTOPOptions{HTTPClient: reappearClient})
	if err != nil || !syncRes2.OK {
		t.Fatalf("SyncAccountItems #2 failed: res=%+v err=%v", syncRes2, err)
	}

	var st, rmReason string
	var rmAt *string
	var rmFlag int
	err = store.Reader().QueryRowContext(ctx, `
		SELECT status, removed_at, removed_reason, removed_suspected_violation
		FROM platform_items WHERE item_id = 'it-online'
	`).Scan(&st, &rmAt, &rmReason, &rmFlag)
	if err != nil {
		t.Fatalf("query restored item: %v", err)
	}
	if st != "online" || rmAt != nil || rmReason != "" || rmFlag != 0 {
		t.Fatalf("expected restored online item with cleared removed_* fields, got status=%q removed_at=%v reason=%q flag=%d", st, rmAt, rmReason, rmFlag)
	}
}

func TestInvestigateRemovedItem_ClassificationAndOpportunityMirror(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("ensure autopilot migrations: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-probe', 'ProbeShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, removed_at, removed_reason, created_at, updated_at)
		VALUES
			(?, 'it-vio', 'Notion Plus', 19.9, 'deleted', ?, ?, ?, ?),
			(?, 'it-fail', 'Gone Item', 29.9, 'deleted', ?, ?, ?, ?),
			(?, 'it-ok', 'Hidden Item', 39.9, 'deleted', ?, ?, ?, ?)
	`,
		accID, nowStr, DefaultRemovedItemReason, nowStr, nowStr,
		accID, nowStr, DefaultRemovedItemReason, nowStr, nowStr,
		accID, nowStr, DefaultRemovedItemReason, nowStr, nowStr,
	)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (channel, supplier_id, upstream_sku, title, category_key, status, listed_item_id, created_at, updated_at)
		VALUES ('xianyu', 1, 'sku-1', 'Notion Plus 12M', 'notion', 'listed', 'it-vio', ?, ?)
	`, nowStr, nowStr)

	origProbe := GetItemDetailForProbe
	defer func() { GetItemDetailForProbe = origProbe }()

	// Case 1: Detail returns violation keyword -> suspected=true and mirrored to opportunity_pool without blacklisting.
	GetItemDetailForProbe = func(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemDetailResult {
		switch itemID {
		case "it-vio":
			return &ItemDetailResult{
				Success:  true,
				Snapshot: map[string]any{"violationReason": "涉嫌违禁信息，详情图含违规词"},
				Message:  "ok",
			}
		case "it-fail":
			return &ItemDetailResult{
				Success: false,
				Message: "ITEM_NOT_EXIST",
			}
		default:
			return &ItemDetailResult{
				Success:  true,
				Snapshot: map[string]any{"statusText": "已转为草稿"},
				Message:  "ok",
			}
		}
	}

	r1, s1 := InvestigateRemovedItem(ctx, store, accID, "unb=1", "it-vio", nil)
	if !s1 || !strings.Contains(r1, "违规") {
		t.Fatalf("it-vio expected suspected=true with violation text, got (%q, %v)", r1, s1)
	}
	var oppVio, oppStatus string
	_ = store.Reader().QueryRowContext(ctx, `SELECT violation_reason, status FROM opportunity_pool WHERE listed_item_id = 'it-vio'`).Scan(&oppVio, &oppStatus)
	if !strings.Contains(oppVio, "违禁") || oppStatus != "listed" {
		t.Fatalf("expected opportunity_pool violation_reason updated without blacklisting, got reason=%q status=%q", oppVio, oppStatus)
	}

	// Case 2: Previously online item whose detail fetch fails -> suspected=true.
	r2, s2 := InvestigateRemovedItem(ctx, store, accID, "unb=1", "it-fail", nil)
	if !s2 || !strings.Contains(r2, "ITEM_NOT_EXIST") {
		t.Fatalf("it-fail expected suspected=true on failed probe for removed online item, got (%q, %v)", r2, s2)
	}

	// Case 3: Detail succeeds with non-violation status text -> suspected=false.
	r3, s3 := InvestigateRemovedItem(ctx, store, accID, "unb=1", "it-ok", nil)
	if s3 || !strings.Contains(r3, "草稿") {
		t.Fatalf("it-ok expected suspected=false, got (%q, %v)", r3, s3)
	}
}
