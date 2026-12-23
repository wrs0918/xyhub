package suppliers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestPreflight_CheckBalance_BlocksZeroBalanceWhenCostUnknown(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/balance" {
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.0})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Supplier has balance endpoint returning 0.0, but no product lookup endpoint (GetProduct -> unsupported)
	// and product has no manual cost_cny in supplier_params_json (CostCNY == nil).
	sup := &db.Supplier{
		ID:      101,
		Name:    "ZeroBalNoPriceSup",
		Adapter: "generic_http",
		BaseURL: srv.URL,
		Enabled: true,
		ConfigJSON: `{
			"currency": "CNY", "fx": 1, "auth": {"type": "none"},
			"balance": {"path": "/balance", "balance_path": "balance"}
		}`,
	}
	prod := &db.Product{
		ID:          101,
		SKUCode:     "SKU-ZERO-BAL",
		UpstreamSKU: "UP-ZERO-BAL",
	}
	adapter, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}

	pf := Preflight(ctx, adapter, prod, 30.0, 1, true)
	if pf.OK || pf.BlockedReason != "insufficient_balance" {
		t.Fatalf("expected insufficient_balance block when balance=0.0 and cost unknown, got OK=%v reason=%q err=%q",
			pf.OK, pf.BlockedReason, pf.Error)
	}
}
