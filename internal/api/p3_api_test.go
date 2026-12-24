package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
)

func TestP3API_AutomationRuns_BulkImport_QuickReplies_Note(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := &config.Settings{APIToken: "test-token-p3"}
	srv := NewServer(cfg, store, &Options{})
	router := srv.Router()

	authReq := func(method, target string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}

	// 1. ClaimAutomationRun idempotency + GET /api/automation/runs
	ok1, err := store.ClaimAutomationRun(ctx, db.AutomationRun{
		RunKey:    "flower:1:5127641642534023429",
		TaskType:  "flower",
		AccountID: 1,
		TargetID:  "5127641642534023429",
		Status:    "claimed",
	})
	if err != nil || !ok1 {
		t.Fatalf("first ClaimAutomationRun should succeed, got ok=%v err=%v", ok1, err)
	}
	ok2, err := store.ClaimAutomationRun(ctx, db.AutomationRun{
		RunKey:    "flower:1:5127641642534023429",
		TaskType:  "flower",
		AccountID: 1,
		TargetID:  "5127641642534023429",
		Status:    "claimed",
	})
	if err != nil || ok2 {
		t.Fatalf("second ClaimAutomationRun with same run_key must return false, got ok=%v err=%v", ok2, err)
	}
	_ = store.RecordAutomationRun(ctx, db.AutomationRun{
		RunKey:    "flower:1:5127641642534023429",
		TaskType:  "flower",
		AccountID: 1,
		TargetID:  "5127641642534023429",
		Status:    "success",
		Message:   "ok",
	})

	rr := authReq(http.MethodGet, "/api/automation/runs?task_type=flower&limit=10", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/automation/runs status=%d body=%s", rr.Code, rr.Body.String())
	}
	var runsResp struct {
		Runs    []db.AutomationRun `json:"runs"`
		Summary map[string]int     `json:"summary"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &runsResp); err != nil {
		t.Fatalf("decode runsResp: %v", err)
	}
	if len(runsResp.Runs) != 1 || runsResp.Runs[0].Status != "success" || runsResp.Summary["success_24h"] != 1 {
		t.Fatalf("unexpected runsResp: %+v", runsResp)
	}

	// 2. CSV Bulk Import compliance gate
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO accounts (id, account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES (1, 'acc-bulk', 'BulkShop', 'unb=1', 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	csvText := strings.Join([]string{
		"title,description,price_cny,quantity,category_name,image_urls",
		"合法软件教程,正版学习笔记,19.9,5,电子资料,https://img.example.com/a.jpg",
		"VPN代理节点,高速翻墙节点,29.9,1,网络工具,",
	}, "\n")
	rrBulk := authReq(http.MethodPost, "/api/listings/bulk-import", map[string]any{
		"csv_text":       csvText,
		"save_as_preset": true,
	})
	if rrBulk.Code != http.StatusOK {
		t.Fatalf("POST /api/listings/bulk-import status=%d body=%s", rrBulk.Code, rrBulk.Body.String())
	}
	var bulkResp struct {
		Created int `json:"created"`
		Blocked int `json:"blocked"`
	}
	_ = json.Unmarshal(rrBulk.Body.Bytes(), &bulkResp)
	if bulkResp.Created != 1 || bulkResp.Blocked != 1 {
		t.Fatalf("expected created=1 blocked=1, got %+v (%s)", bulkResp, rrBulk.Body.String())
	}

	// 3. Quick Replies roundtrip
	rrQR := authReq(http.MethodPut, "/api/chat/quick-replies", map[string]any{
		"items": []map[string]string{
			{"title": "现货", "content": "有现货，拍下秒发"},
		},
	})
	if rrQR.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/quick-replies status=%d body=%s", rrQR.Code, rrQR.Body.String())
	}
	rrQRGet := authReq(http.MethodGet, "/api/chat/quick-replies", nil)
	if rrQRGet.Code != http.StatusOK || !strings.Contains(rrQRGet.Body.String(), "有现货，拍下秒发") {
		t.Fatalf("GET /api/chat/quick-replies unexpected: %d %s", rrQRGet.Code, rrQRGet.Body.String())
	}

	// 4. Buyer Note update
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, created_at, updated_at)
		VALUES (1, 'conv-note-1', 'seller', 'b1', '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	rrNote := authReq(http.MethodPatch, "/api/chat/conversations/conv-note-1/note", map[string]string{
		"buyer_note": "老客户已发货过一次",
	})
	if rrNote.Code != http.StatusOK || !strings.Contains(rrNote.Body.String(), "老客户") {
		t.Fatalf("PATCH note unexpected: %d %s", rrNote.Code, rrNote.Body.String())
	}
}
