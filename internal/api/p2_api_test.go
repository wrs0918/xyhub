package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func makeTinyPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 180, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode tiny png: %v", err)
	}
	return buf.Bytes()
}

func TestP2API_ProductBindingsCRUDVerifyTestDeliveryAndSupplierGuard(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bal-rich":
			_, _ = w.Write([]byte(`{"balance": 500.0, "currency": "CNY"}`))
		case "/prod/sku-cheap":
			_, _ = w.Write([]byte(`{"id":"sku-cheap","name":"Cheap Auto","price":12.0,"stock":8,"inStock":true,"requiresEmail":false}`))
		case "/prod/sku-exp":
			_, _ = w.Write([]byte(`{"id":"sku-exp","name":"Expensive Auto","price":22.0,"stock":5,"inStock":true,"requiresEmail":false}`))
		case "/prod/sku-email":
			_, _ = w.Write([]byte(`{"id":"sku-email","name":"Email Activation","price":9.0,"stock":10,"inStock":true,"requiresEmail":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSup.Close()
	srv.SupplierOpts = append(srv.SupplierOpts, suppliers.WithAllowPrivate(true))

	// Create 2 suppliers
	createSup := func(name string) int64 {
		rec := doJSON(t, router, http.MethodPost, "/api/suppliers", map[string]any{
			"name":     name,
			"adapter":  "generic_http",
			"base_url": mockSup.URL,
			"api_key":  "sup-key-123",
			"config": map[string]any{
				"allow_private_network": true,
				"currency":              "CNY",
				"balance":               map[string]any{"path": "/bal-rich", "balance_path": "balance"},
				"product":               map[string]any{"path": "/prod/{upstream_sku}"},
			},
		}, authHdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("create supplier %s = %d: %s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}
	sup1ID := createSup("SupOne")
	sup2ID := createSup("SupTwo")

	// Create product with primary supplier sup1ID & delivery_method="auto"
	prodRec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "MULTI-1",
		"name":              "Multi Source Rule",
		"default_price_cny": 40.0,
		"delivery_mode":     "supplier",
		"delivery_method":   "auto",
		"warranty_type":     "first_login",
		"supplier_id":       sup1ID,
		"upstream_sku":      "sku-exp",
		"min_profit_cny":    2.0,
	}, authHdr)
	if prodRec.Code != http.StatusOK {
		t.Fatalf("create product = %d: %s", prodRec.Code, prodRec.Body.String())
	}
	var prod struct {
		ID             int64  `json:"id"`
		DeliveryMethod string `json:"delivery_method"`
	}
	_ = json.Unmarshal(prodRec.Body.Bytes(), &prod)
	if prod.DeliveryMethod != "auto" {
		t.Fatalf("expected delivery_method=auto, got %q", prod.DeliveryMethod)
	}

	// Primary binding should have been auto-synced
	listRec := doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/products/%d/bindings", prod.ID), nil, authHdr)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET bindings = %d: %s", listRec.Code, listRec.Body.String())
	}
	var initialBindings []map[string]any
	_ = json.Unmarshal(listRec.Body.Bytes(), &initialBindings)
	if len(initialBindings) != 1 || initialBindings[0]["upstream_sku"] != "sku-exp" {
		t.Fatalf("expected 1 synced primary binding, got %+v", initialBindings)
	}

	// Invalid warranty_tier -> 400
	badRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/bindings", prod.ID), map[string]any{
		"supplier_id":     sup2ID,
		"upstream_sku":    "sku-cheap",
		"warranty_tier":   "invalid_tier",
		"delivery_method": "auto",
	}, authHdr)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid warranty_tier status = %d, want 400", badRec.Code)
	}

	// Create secondary cheap binding -> defaults verified=false
	addCheapRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/bindings", prod.ID), map[string]any{
		"supplier_id":     sup2ID,
		"upstream_sku":    "sku-cheap",
		"warranty_tier":   "first_login",
		"delivery_method": "auto",
		"priority":        2,
	}, authHdr)
	if addCheapRec.Code != http.StatusOK {
		t.Fatalf("POST cheap binding = %d: %s", addCheapRec.Code, addCheapRec.Body.String())
	}
	var cheapBind struct {
		ID       int64 `json:"id"`
		Verified bool  `json:"verified"`
	}
	_ = json.Unmarshal(addCheapRec.Body.Bytes(), &cheapBind)
	if cheapBind.Verified {
		t.Fatalf("new secondary binding must default verified=false")
	}

	// Create email-required binding (same delivery_method=auto so verify catches RequiresEmail conflict!)
	addEmailRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/bindings", prod.ID), map[string]any{
		"supplier_id":     sup2ID,
		"upstream_sku":    "sku-email",
		"warranty_tier":   "first_login",
		"delivery_method": "auto",
		"priority":        3,
	}, authHdr)
	if addEmailRec.Code != http.StatusOK {
		t.Fatalf("POST email binding = %d: %s", addEmailRec.Code, addEmailRec.Body.String())
	}
	var emailBind struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(addEmailRec.Body.Bytes(), &emailBind)

	// Verify email-required binding with delivery_method=auto and no params.email -> rejected!
	verifyEmailRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/bindings/%d/verify", prod.ID, emailBind.ID), map[string]any{}, authHdr)
	if verifyEmailRec.Code != http.StatusOK {
		t.Fatalf("POST verify email binding = %d: %s", verifyEmailRec.Code, verifyEmailRec.Body.String())
	}
	var verifyEmailResp struct {
		OK                    bool     `json:"ok"`
		CompatibilityWarnings []string `json:"compatibility_warnings"`
		Binding               struct {
			Verified bool `json:"verified"`
		} `json:"binding"`
	}
	_ = json.Unmarshal(verifyEmailRec.Body.Bytes(), &verifyEmailResp)
	if verifyEmailResp.OK || verifyEmailResp.Binding.Verified || len(verifyEmailResp.CompatibilityWarnings) == 0 {
		t.Fatalf("expected email conflict to reject verify, got %+v", verifyEmailResp)
	}

	// Verify cheap binding -> passes, verified=true, records cost=12 & stock=8
	verifyCheapRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/bindings/%d/verify", prod.ID, cheapBind.ID), map[string]any{}, authHdr)
	if verifyCheapRec.Code != http.StatusOK {
		t.Fatalf("POST verify cheap binding = %d: %s", verifyCheapRec.Code, verifyCheapRec.Body.String())
	}
	var verifyCheapResp struct {
		OK      bool `json:"ok"`
		Binding struct {
			Verified    bool     `json:"verified"`
			LastCostCNY *float64 `json:"last_cost_cny"`
			LastStock   *int     `json:"last_stock"`
		} `json:"binding"`
	}
	_ = json.Unmarshal(verifyCheapRec.Body.Bytes(), &verifyCheapResp)
	if !verifyCheapResp.OK || !verifyCheapResp.Binding.Verified || verifyCheapResp.Binding.LastCostCNY == nil || *verifyCheapResp.Binding.LastCostCNY != 12.0 {
		t.Fatalf("expected cheap binding verified with cost=12, got %+v", verifyCheapResp)
	}

	// test-delivery should pick cheapest verified eligible binding (sku-cheap, ¥12) while preserving DryRunResult fields
	tdRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", prod.ID), map[string]any{
		"amount_cny": 40.0,
	}, authHdr)
	if tdRec.Code != http.StatusOK {
		t.Fatalf("POST test-delivery = %d: %s", tdRec.Code, tdRec.Body.String())
	}
	var tdResp struct {
		OK              bool     `json:"ok"`
		Mode            string   `json:"mode"`
		Spent           bool     `json:"spent"`
		UpstreamSKU     string   `json:"upstream_sku"`
		CostCNY         *float64 `json:"cost_cny"`
		MarginCNY       *float64 `json:"margin_cny"`
		SelectedBinding *struct {
			Binding struct {
				ID int64 `json:"id"`
			} `json:"binding"`
		} `json:"selected_binding"`
		BindingEvaluations []map[string]any `json:"binding_evaluations"`
	}
	_ = json.Unmarshal(tdRec.Body.Bytes(), &tdResp)
	if !tdResp.OK || tdResp.Mode != "supplier" || tdResp.Spent || tdResp.UpstreamSKU != "sku-cheap" ||
		tdResp.CostCNY == nil || *tdResp.CostCNY != 12.0 || tdResp.SelectedBinding == nil ||
		tdResp.SelectedBinding.Binding.ID != cheapBind.ID || len(tdResp.BindingEvaluations) != 3 {
		t.Fatalf("unexpected multi-source test-delivery response: %s", tdRec.Body.String())
	}

	// Supplier deletion guard MUST block deleting sup2ID because it has bindings (even when products.supplier_id = sup1ID)
	delSup2Rec := doJSON(t, router, http.MethodDelete, fmt.Sprintf("/api/suppliers/%d", sup2ID), nil, authHdr)
	if delSup2Rec.Code != http.StatusConflict {
		t.Fatalf("delete supplier with bindings = %d, want 409 Conflict; body=%s", delSup2Rec.Code, delSup2Rec.Body.String())
	}

	// PATCH binding to disable cheap binding, then DELETE email binding, then force delete sup2ID
	patchRec := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/products/%d/bindings/%d", prod.ID, cheapBind.ID), map[string]any{
		"enabled": false,
	}, authHdr)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH binding = %d: %s", patchRec.Code, patchRec.Body.String())
	}
	delBindRec := doJSON(t, router, http.MethodDelete, fmt.Sprintf("/api/products/%d/bindings/%d", prod.ID, emailBind.ID), nil, authHdr)
	if delBindRec.Code != http.StatusOK {
		t.Fatalf("DELETE binding = %d: %s", delBindRec.Code, delBindRec.Body.String())
	}
	// sup2 still has disabled cheapBind -> still 409 without force, 200 with force=true
	delSup2Force := doJSON(t, router, http.MethodDelete, fmt.Sprintf("/api/suppliers/%d?force=true", sup2ID), nil, authHdr)
	if delSup2Force.Code != http.StatusOK {
		t.Fatalf("force delete supplier = %d: %s", delSup2Force.Code, delSup2Force.Body.String())
	}
	_ = ctx
}

func TestP2API_SettingsOCRRedactionAndComplianceScanImageAndPublishGate(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	// 1. Mock Vision OCR endpoint
	var qrMode atomic.Bool
	qrMode.Store(true)
	mockOCR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if qrMode.Load() {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"extracted_text\":\"加V扫码\",\"has_qr_code\":true,\"has_contact_info\":true,\"has_external_url\":false,\"has_watermark\":false,\"risk_notes\":\"包含二维码\"}"}}]}`))
		} else {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"extracted_text\":\"会员月卡自动发货\",\"has_qr_code\":false,\"has_contact_info\":false,\"has_external_url\":false,\"has_watermark\":false,\"risk_notes\":\"\"}"}}]}`))
		}
	}))
	defer mockOCR.Close()
	srv.ImageOCRHTTPClient = mockOCR.Client()

	// 2. Calling /api/compliance/scan-image before OCR is configured -> HTTP 400 ConfigMissing
	uploadsDir := filepath.Join(cfg.DataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	imgPath := filepath.Join(uploadsDir, "cover.png")
	if err := os.WriteFile(imgPath, makeTinyPNGBytes(t), 0o644); err != nil {
		t.Fatalf("write cover.png: %v", err)
	}

	unconfRec := doJSON(t, router, http.MethodPost, "/api/compliance/scan-image", map[string]any{
		"image_path": "/uploads/cover.png",
	}, authHdr)
	if unconfRec.Code != http.StatusBadRequest {
		t.Fatalf("unconfigured scan-image = %d, want 400; body=%s", unconfRec.Code, unconfRec.Body.String())
	}

	// 3. Save P2 OCR settings and verify redaction & placeholder guard
	patchSet := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"image_ocr_enabled":                  true,
		"image_ocr_base_url":                 mockOCR.URL,
		"image_ocr_api_key":                  "sk-ocr-secret-9999",
		"image_ocr_model":                    "gpt-4o-mini",
		"image_ocr_proxy_url":                "http://user1:secretpass@proxy.example.com:8080?token=t123",
		"autolist_ai_image_fallback_enabled": false,
	}, authHdr)
	if patchSet.Code != http.StatusOK {
		t.Fatalf("PATCH settings = %d: %s", patchSet.Code, patchSet.Body.String())
	}
	var setResp map[string]any
	_ = json.Unmarshal(patchSet.Body.Bytes(), &setResp)
	if _, leaked := setResp["image_ocr_api_key"]; leaked {
		t.Fatalf("image_ocr_api_key leaked in settings response")
	}
	if setResp["image_ocr_api_key_set"] != true || setResp["image_ocr_enabled"] != true || setResp["autolist_ai_image_fallback_enabled"] != false {
		t.Fatalf("unexpected P2 settings fields: %+v", setResp)
	}
	if proxyStr, _ := setResp["image_ocr_proxy_url"].(string); strings.Contains(proxyStr, "secretpass") || strings.Contains(proxyStr, "t123") || (!strings.Contains(proxyStr, security.Mask) && !strings.Contains(strings.ToUpper(proxyStr), "%2A%2A%2A")) {
		t.Fatalf("image_ocr_proxy_url not properly redacted: %q", proxyStr)
	}

	// Placeholder sent back must NOT overwrite real secrets
	_ = doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"image_ocr_api_key":   security.Mask,
		"image_ocr_proxy_url": setResp["image_ocr_proxy_url"],
	}, authHdr)
	storedKey, _, _ := srv.Store.GetSetting(ctx, "image_ocr_api_key", "")
	storedProxy, _, _ := srv.Store.GetSetting(ctx, "image_ocr_proxy_url", "")
	if storedKey != "sk-ocr-secret-9999" || storedProxy != "http://user1:secretpass@proxy.example.com:8080?token=t123" {
		t.Fatalf("placeholder overwrote stored OCR secrets: key=%q proxy=%q", storedKey, storedProxy)
	}

	// 4. Manual scan-image with QR blocked -> passed=false, verdict=block
	scanBlockRec := doJSON(t, router, http.MethodPost, "/api/compliance/scan-image", map[string]any{
		"image_path": "/uploads/cover.png",
	}, authHdr)
	if scanBlockRec.Code != http.StatusOK {
		t.Fatalf("scan-image block = %d: %s", scanBlockRec.Code, scanBlockRec.Body.String())
	}
	var scanBlock struct {
		Passed    bool   `json:"passed"`
		Verdict   string `json:"verdict"`
		HasQRCode bool   `json:"has_qr_code"`
	}
	_ = json.Unmarshal(scanBlockRec.Body.Bytes(), &scanBlock)
	if scanBlock.Passed || scanBlock.Verdict != "block" || !scanBlock.HasQRCode {
		t.Fatalf("expected OCR block with has_qr_code=true, got %+v", scanBlock)
	}

	// 5. Publish listing with OCR-blocked image when image_ocr_enabled=true -> aborted with HTTP 400 before PublishItem
	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-ocr', 'OCRAcc', 'unb=123', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()

	listRec := doJSON(t, router, http.MethodPost, "/api/listings", map[string]any{
		"account_id":  accID,
		"title":       "测试主图合规发布",
		"description": "测试文案",
		"price_cny":   19.9,
		"quantity":    1,
		"image_paths": []string{"/uploads/cover.png"},
	}, authHdr)
	if listRec.Code != http.StatusOK {
		t.Fatalf("create listing = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listing struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listing)

	pubRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/listings/%d/publish", listing.ID), map[string]any{
		"dry_run": false,
	}, authHdr)
	if pubRec.Code != http.StatusBadRequest {
		t.Fatalf("publish with OCR-blocked image = %d, want 400; body=%s", pubRec.Code, pubRec.Body.String())
	}
	if !strings.Contains(pubRec.Body.String(), "主图 OCR 合规拦截") {
		t.Fatalf("expected OCR block detail, got %s", pubRec.Body.String())
	}

	// 5b. Relist execute populates AIConfig and blocks OCR-rejected image when image_ocr_enabled=true
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, description, price_cny, quantity, status, image_urls_json, created_at, updated_at)
		VALUES (?, 'relist-ocr-item-1', '测试重发商品', '合规描述', 25.0, 1, 'online', '["/uploads/cover.png"]', ?, ?)
	`, accID, nowStr, nowStr)
	relRec := doJSON(t, router, http.MethodPost, "/api/exposure/relist-execute", map[string]any{
		"item_id":       "relist-ocr-item-1",
		"title":         "测试重发商品",
		"description":   "合规描述",
		"price_cny":     25.0,
		"refresh_image": false,
		"mode":          "schedule_peak",
		"peak_hour_cst": 20,
	}, authHdr)
	if relRec.Code != http.StatusBadRequest || !strings.Contains(relRec.Body.String(), "主图 OCR 合规拦截") {
		t.Fatalf("expected relist-execute OCR block, got %d: %s", relRec.Code, relRec.Body.String())
	}

	// 6. Clean image passes scan-image
	qrMode.Store(false)
	scanPassRec := doJSON(t, router, http.MethodPost, "/api/compliance/scan-image", map[string]any{
		"image_path": "/uploads/cover.png",
	}, authHdr)
	if scanPassRec.Code != http.StatusOK {
		t.Fatalf("scan-image pass = %d: %s", scanPassRec.Code, scanPassRec.Body.String())
	}
	var scanPass struct {
		Passed  bool   `json:"passed"`
		Verdict string `json:"verdict"`
	}
	_ = json.Unmarshal(scanPassRec.Body.Bytes(), &scanPass)
	if !scanPass.Passed || scanPass.Verdict != "pass" {
		t.Fatalf("expected OCR pass, got %+v", scanPass)
	}
}

func TestP2API_ChannelsRedactMergeSSRFAndSyncAndPriceSyncTrigger(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	var outboundCalls atomic.Int32
	var lastSig string
	var lastPayload map[string]any
	mockWebhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outboundCalls.Add(1)
		lastSig = r.Header.Get("X-Webhook-Signature")
		_ = json.NewDecoder(r.Body).Decode(&lastPayload)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer mockWebhook.Close()

	// 1. SSRF URLs on POST /api/channels must be rejected (HTTP 400)
	for _, ssrfCfg := range []map[string]any{
		{"outbound_webhook_url": "http://127.0.0.1:8080/hook"},
		{"outbound": map[string]any{"url": "http://169.254.169.254/latest/meta-data"}},
		{"outbound_api_base": "http://10.0.0.1/api"},
	} {
		rec := doJSON(t, router, http.MethodPost, "/api/channels", map[string]any{
			"code":   "ssrf-ch",
			"name":   "SSRF Test",
			"kind":   "inbound",
			"config": ssrfCfg,
		}, authHdr)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for SSRF config %+v, got %d: %s", ssrfCfg, rec.Code, rec.Body.String())
		}
	}

	// 2. Create channel with public URL + secret query token, verify GET redacts config
	createCh := doJSON(t, router, http.MethodPost, "/api/channels", map[string]any{
		"code":   "storefront-1",
		"name":   "Private Storefront",
		"kind":   "inbound",
		"secret": "wh-sec-123",
		"config": map[string]any{
			"outbound_webhook_url": "https://93.184.216.34/hook?token=supersecret999",
			"api_key":              "psk_channel_secret_888",
			"outbound_map": map[string]any{
				"CH-SKU-1": "ext-item-1",
			},
		},
	}, authHdr)
	if createCh.Code != http.StatusOK {
		t.Fatalf("create channel = %d: %s", createCh.Code, createCh.Body.String())
	}
	var chResp struct {
		ID     int64          `json:"id"`
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(createCh.Body.Bytes(), &chResp)
	if chResp.Config["api_key"] != security.Mask || strings.Contains(fmt.Sprint(chResp.Config["outbound_webhook_url"]), "supersecret999") {
		t.Fatalf("GET/POST channel config not redacted: %+v", chResp.Config)
	}

	// 3. PATCH channel with masked placeholder preserves stored secret, and SSRF on PATCH is rejected
	ssrfPatch := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/channels/%d", chResp.ID), map[string]any{
		"config": map[string]any{
			"outbound": map[string]any{"url": "http://127.0.0.1:9999/bad"},
		},
	}, authHdr)
	if ssrfPatch.Code != http.StatusBadRequest {
		t.Fatalf("SSRF on PATCH channel = %d, want 400", ssrfPatch.Code)
	}

	mergePatch := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/channels/%d", chResp.ID), map[string]any{
		"config": map[string]any{
			"outbound_webhook_url": chResp.Config["outbound_webhook_url"],
			"api_key":              security.Mask,
			"currency":             "CNY",
			"outbound_map": map[string]any{
				"CH-SKU-1": "ext-item-1",
			},
		},
	}, authHdr)
	if mergePatch.Code != http.StatusOK {
		t.Fatalf("merge PATCH channel = %d: %s", mergePatch.Code, mergePatch.Body.String())
	}
	var rawCfgJSON string
	_ = srv.Store.Reader().QueryRowContext(ctx, `SELECT config_json FROM channel_configs WHERE id = ?`, chResp.ID).Scan(&rawCfgJSON)
	if !strings.Contains(rawCfgJSON, "supersecret999") || !strings.Contains(rawCfgJSON, "psk_channel_secret_888") || !strings.Contains(rawCfgJSON, `"currency":"CNY"`) {
		t.Fatalf("MergeConfig failed to preserve secrets or apply update: %s", rawCfgJSON)
	}

	// 4. Point channel outbound_webhook_url directly in DB to mockWebhook and enable AllowPrivate on Server.ChannelSyncOpts for sync test
	updatedCfg := map[string]any{
		"outbound_webhook_url": mockWebhook.URL + "/sync",
		"currency":             "CNY",
		"outbound_map": map[string]any{
			"CH-SKU-1": "ext-item-1",
		},
	}
	cfgBytes, _ := json.Marshal(updatedCfg)
	if _, err := srv.Store.DB.ExecContext(ctx, `UPDATE channel_configs SET config_json = ? WHERE id = ?`, string(cfgBytes), chResp.ID); err != nil {
		t.Fatalf("update channel config_json: %v", err)
	}
	srv.ChannelSyncOpts = []channels.OutboundSyncOptions{{
		HTTPClient:   mockWebhook.Client(),
		AllowPrivate: true,
	}}

	// Create product + stock
	prodRec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "CH-SKU-1",
		"name":              "Channel Sync Prod",
		"default_price_cny": 35.0,
		"delivery_mode":     "stock",
		"active":            true,
	}, authHdr)
	if prodRec.Code != http.StatusOK {
		t.Fatalf("create product = %d: %s", prodRec.Code, prodRec.Body.String())
	}
	var prod struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(prodRec.Body.Bytes(), &prod)
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at)
		VALUES (?, 'CARD-1', 'available', ?), (?, 'CARD-2', 'available', ?)
	`, prod.ID, db.FormatUTCTime(db.NowUTC()), prod.ID, db.FormatUTCTime(db.NowUTC()))

	// 5. Manual POST /api/channels/{id}/sync
	syncRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/channels/%d/sync", chResp.ID), map[string]any{}, authHdr)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /api/channels/{id}/sync = %d: %s", syncRec.Code, syncRec.Body.String())
	}
	var syncResp struct {
		OK     bool `json:"ok"`
		Synced int  `json:"synced"`
	}
	_ = json.Unmarshal(syncRec.Body.Bytes(), &syncResp)
	if !syncResp.OK || syncResp.Synced != 1 || outboundCalls.Load() != 1 || !strings.HasPrefix(lastSig, "sha256=") {
		t.Fatalf("unexpected sync result: resp=%+v calls=%d sig=%q", syncResp, outboundCalls.Load(), lastSig)
	}
	if stockVal, _ := lastPayload["stock"].(float64); stockVal != 2 {
		t.Fatalf("expected stock=2 in outbound payload, got %+v", lastPayload)
	}

	// 6. GET /api/channels/{id}/sync-logs & GET /api/channels shows last_sync_status=ok
	logsRec := doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/channels/%d/sync-logs", chResp.ID), nil, authHdr)
	if logsRec.Code != http.StatusOK {
		t.Fatalf("GET sync-logs = %d: %s", logsRec.Code, logsRec.Body.String())
	}
	var logs []map[string]any
	_ = json.Unmarshal(logsRec.Body.Bytes(), &logs)
	if len(logs) != 1 || logs[0]["status"] != "ok" || logs[0]["external_item_id"] != "ext-item-1" {
		t.Fatalf("unexpected sync logs: %+v", logs)
	}

	// 7. POST /api/products/{id}/sync-price triggers async outbound sync
	priceSyncRec := doJSON(t, router, http.MethodPost, "/api/products/"+strconv.FormatInt(prod.ID, 10)+"/sync-price", map[string]any{
		"price_cny": 49.5,
	}, authHdr)
	if priceSyncRec.Code != http.StatusOK {
		t.Fatalf("POST sync-price = %d: %s", priceSyncRec.Code, priceSyncRec.Body.String())
	}
	channels.FlushOutboundSync()
	if outboundCalls.Load() < 2 {
		t.Fatalf("expected sync-price to trigger async outbound sync, calls=%d", outboundCalls.Load())
	}
	if priceVal, _ := lastPayload["price_cny"].(float64); priceVal != 49.5 {
		t.Fatalf("expected updated price_cny=49.5 in outbound payload, got %+v", lastPayload)
	}
}
