package xianyu

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestCookieCloudEncryptDecryptRoundTrip(t *testing.T) {
	uuidStr := "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
	password := "s3cr3t-pass"
	plain := []byte(`{"cookie_data":{"goofish.com":[{"name":"unb","value":"2200889900","domain":".goofish.com"}]}}`)

	enc, err := EncryptCookieCloudPayload(uuidStr, password, plain)
	if err != nil {
		t.Fatalf("EncryptCookieCloudPayload: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte("Salted__")) {
		t.Fatalf("expected OpenSSL Salted__ prefix")
	}

	dec, err := DecryptCookieCloudPayload(uuidStr, password, enc)
	if err != nil {
		t.Fatalf("DecryptCookieCloudPayload: %v", err)
	}
	if !bytes.Equal(dec, plain) {
		t.Fatalf("decrypted mismatch: got %q want %q", string(dec), string(plain))
	}

	if _, err := DecryptCookieCloudPayload(uuidStr, "wrong-password", enc); err == nil {
		t.Fatalf("expected error with wrong password")
	}
}

func TestCookieCloudDecrypt_AES128FallbackAndGzip(t *testing.T) {
	uuidStr := "uuid-128-test"
	password := "pass-128-test"
	passphrase, err := deriveCookieCloudPassphrase(uuidStr, password)
	if err != nil {
		t.Fatalf("deriveCookieCloudPassphrase: %v", err)
	}

	plainJSON := []byte(`{"cookie_data":{"goofish.com":[{"name":"unb","value":"778899","domain":".goofish.com"}]}}`)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(plainJSON)
	_ = gw.Close()

	block, err := aes.NewCipher([]byte(passphrase))
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	padded := pkcs7Pad(gzBuf.Bytes(), aes.BlockSize)
	ct := make([]byte, len(padded))
	iv := make([]byte, aes.BlockSize)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	enc := base64.StdEncoding.EncodeToString(ct)
	dec, err := DecryptCookieCloudPayload(uuidStr, password, enc)
	if err != nil {
		t.Fatalf("DecryptCookieCloudPayload AES-128+gzip: %v", err)
	}
	if !bytes.Equal(dec, plainJSON) {
		t.Fatalf("got %q want %q", string(dec), string(plainJSON))
	}
}

func TestExtractGoofishCookiesFromCookieCloud_Precedence(t *testing.T) {
	payload := map[string]any{
		"cookie_data": map[string]any{
			"taobao.com": []map[string]any{
				{"name": "unb", "value": "111111", "domain": ".taobao.com"},
				{"name": "_m_h5_tk", "value": "tb_tok_123", "domain": ".taobao.com"},
				{"name": "cna", "value": "tb_cna", "domain": ".taobao.com"},
			},
			"goofish.com": []map[string]any{
				{"name": "_m_h5_tk", "value": "gf_tok_999", "domain": ".goofish.com"},
				{"name": "x5sec", "value": "x5_fresh_token", "domain": "h5api.m.goofish.com"},
			},
			"google.com": []map[string]any{
				{"name": "NID", "value": "should_be_ignored", "domain": ".google.com"},
			},
		},
	}
	raw, _ := json.Marshal(payload)

	header, domains, count, err := ExtractGoofishCookiesFromCookieCloud(raw)
	if err != nil {
		t.Fatalf("ExtractGoofishCookiesFromCookieCloud: %v", err)
	}
	if count != 4 {
		t.Errorf("count=%d want 4 (header=%q)", count, header)
	}
	cookies, err := ParseCookie(header)
	if err != nil {
		t.Fatalf("ParseCookie: %v", err)
	}
	if cookies["_m_h5_tk"] != "gf_tok_999" {
		t.Errorf("expected goofish.com to override taobao.com _m_h5_tk, got %q", cookies["_m_h5_tk"])
	}
	if cookies["unb"] != "111111" || cookies["cna"] != "tb_cna" || cookies["x5sec"] != "x5_fresh_token" {
		t.Errorf("unexpected cookies map: %+v", cookies)
	}
	if _, leaked := cookies["NID"]; leaked {
		t.Errorf("non-goofish cookie NID should not be included")
	}
	if len(domains) != 3 {
		t.Errorf("expected 3 domains (goofish.com, h5api.m.goofish.com, taobao.com), got %v", domains)
	}
}

func TestApplyCookieCloudPayload_MergesClearsRiskAndInsertsNew(t *testing.T) {
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	now := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, cookie_status, last_error, created_at, updated_at)
		VALUES ('2200556677', '风控恢复号', 'unb=2200556677; keep_me=yes; _m_h5_tk=old_tok', 1, 'risk_control', 'RGV587', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	acctDBID, _ := res.LastInsertId()

	guard := NewRiskGuard(time.Millisecond, nil)
	guard.OpenCircuit(acctDBID)
	if open, _ := guard.IsCircuitOpen(acctDBID); !open {
		t.Fatalf("expected circuit to be open before sync")
	}

	plain, _ := json.Marshal(map[string]any{
		"cookie_data": map[string]any{
			"goofish.com": []map[string]any{
				{"name": "unb", "value": "2200556677", "domain": ".goofish.com"},
				{"name": "_m_h5_tk", "value": "new_tok_123", "domain": ".goofish.com"},
				{"name": "x5sec", "value": "fresh_x5sec_val", "domain": ".goofish.com"},
			},
		},
	})
	enc, err := EncryptCookieCloudPayload("my-uuid", "my-pass", plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	syncRes, err := ApplyCookieCloudPayload(ctx, store, nil, guard, "my-uuid", "my-pass", enc, nil, "push")
	if err != nil {
		t.Fatalf("ApplyCookieCloudPayload: %v", err)
	}
	if !syncRes.Success || syncRes.AccountDBID != acctDBID || !syncRes.HasX5Sec || syncRes.CookiesMerged != 3 {
		t.Fatalf("unexpected syncRes: %+v", syncRes)
	}
	if open, _ := guard.IsCircuitOpen(acctDBID); open {
		t.Errorf("expected circuit breaker to be cleared after CookieCloud sync")
	}

	var cookieStr, cookieStatus, lastErr string
	if err := store.DB.QueryRow(`SELECT cookie, cookie_status, last_error FROM accounts WHERE id = ?`, acctDBID).
		Scan(&cookieStr, &cookieStatus, &lastErr); err != nil {
		t.Fatalf("query account: %v", err)
	}
	if cookieStatus != "valid" || lastErr != "" {
		t.Errorf("expected cookie_status=valid last_error='', got %q %q", cookieStatus, lastErr)
	}
	if !strings.Contains(cookieStr, "keep_me=yes") || !strings.Contains(cookieStr, "x5sec=fresh_x5sec_val") || !strings.Contains(cookieStr, "_m_h5_tk=new_tok_123") {
		t.Errorf("merged cookie missing expected keys: %q", cookieStr)
	}

	// Inserting a brand-new account via rawCookieData.
	newRes, err := ApplyCookieCloudPayload(ctx, store, nil, guard, "", "", "", map[string]any{
		"cookie_data": map[string]any{
			"goofish.com": []map[string]any{
				{"name": "unb", "value": "9988776655", "domain": ".goofish.com"},
				{"name": "cookie2", "value": "brand_new_cookie2", "domain": ".goofish.com"},
			},
		},
	}, "push_raw")
	if err != nil {
		t.Fatalf("ApplyCookieCloudPayload new account: %v", err)
	}
	if newRes.AccountID != "9988776655" || newRes.AccountDBID <= 0 {
		t.Fatalf("unexpected new account result: %+v", newRes)
	}
}

func TestPullFromCookieCloudServer(t *testing.T) {
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	plain, _ := json.Marshal(map[string]any{
		"cookie_data": map[string]any{
			"goofish.com": []map[string]any{
				{"name": "unb", "value": "3344556677", "domain": ".goofish.com"},
				{"name": "x5sec", "value": "pulled_x5sec", "domain": ".goofish.com"},
			},
		},
	})
	enc, err := EncryptCookieCloudPayload("pull-uuid", "pull-pass", plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get/pull-uuid" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"encrypted": enc,
		})
	}))
	defer srv.Close()

	guard := NewRiskGuard(time.Millisecond, nil)
	res, err := PullFromCookieCloudServer(context.Background(), store, nil, guard, srv.URL, "pull-uuid", "pull-pass", srv.Client())
	if err != nil {
		t.Fatalf("PullFromCookieCloudServer: %v", err)
	}
	if !res.Success || res.AccountID != "3344556677" || !res.HasX5Sec || res.Source != "pull" {
		t.Fatalf("unexpected pull result: %+v", res)
	}
}
