package fulfillment_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// TestProp_MultiQtyStockConservationAndAllOrNothing verifies across randomized stock pools
// (including same-day expired ISO-8601 'T' and SQLite ' ' timestamps) and 100+ concurrent
// orders with random quantities in 1..8:
//  1. Conservation: sum(delivered_qty) + remaining_unexpired == initial_unexpired
//  2. Zero duplicate card-keys across all delivered orders
//  3. Zero expired card-keys ever delivered or marked consumed
//  4. Strict All-or-Nothing: failed orders (when available < qty) claim 0 orphan items
//     and report "库存不足：需 N 件，当前可用 M 件".
func TestProp_MultiQtyStockConservationAndAllOrNothing(t *testing.T) {
	rng := rand.New(rand.NewSource(2026120502))
	ctx := context.Background()

	type trialSpec struct {
		orderCount   int
		validStock   int
		expiredStock int
	}
	trials := []trialSpec{
		// Large 140-concurrent-order stress wave against bounded stock with expired items
		{orderCount: 140, validStock: 185, expiredStock: 35},
		// Tight scarcity wave where many large-qty orders fail All-or-Nothing while smaller ones succeed
		{orderCount: 110, validStock: 47, expiredStock: 20},
	}
	for i := 0; i < 12; i++ {
		trials = append(trials, trialSpec{
			orderCount:   20 + rng.Intn(40),
			validStock:   rng.Intn(90),
			expiredStock: 3 + rng.Intn(15),
		})
	}

	for ti, ts := range trials {
		dbPath := filepath.Join(t.TempDir(), fmt.Sprintf("mq_stock_%d.db", ti))
		store, err := db.Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("trial %d open db: %v", ti, err)
		}
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		now := db.NowUTC()
		nowStr := db.FormatUTCTime(now)

		res, err := store.DB.ExecContext(ctx, `
			INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at)
			VALUES ('mq-seller', 'MQShop', 1, 1, ?, ?)
		`, nowStr, nowStr)
		if err != nil {
			t.Fatalf("trial %d insert account: %v", ti, err)
		}
		accID, _ := res.LastInsertId()

		res, err = store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, delivery_mode, delivery_template, low_stock_threshold, active, created_at, updated_at)
			VALUES ('SKU-MQ', '多件卡密商品', 'stock', '感谢购买（共 {quantity} 件）：\n{{codes}}\n祝使用愉快', 5, 1, ?, ?)
		`, nowStr, nowStr)
		if err != nil {
			t.Fatalf("trial %d insert product: %v", ti, err)
		}
		prodID, _ := res.LastInsertId()

		validSet := make(map[string]struct{}, ts.validStock)
		expiredSet := make(map[string]struct{}, ts.expiredStock)

		type seedItem struct {
			code      string
			expiresAt *string
		}
		var seeds []seedItem
		for k := 0; k < ts.validStock; k++ {
			code := fmt.Sprintf("VALID-T%d-K%04d", ti, k)
			validSet[code] = struct{}{}
			var expPtr *string
			if k%2 == 0 {
				future := db.FormatUTCTime(now.Add(2 * time.Hour))
				expPtr = &future
			}
			seeds = append(seeds, seedItem{code: code, expiresAt: expPtr})
		}
		for k := 0; k < ts.expiredStock; k++ {
			code := fmt.Sprintf("EXPIRED-T%d-K%04d", ti, k)
			expiredSet[code] = struct{}{}
			var expStr string
			switch k % 3 {
			case 0:
				// Same-day expired 5 minutes ago in ISO-8601 'T' format (regression for #23!)
				expStr = db.FormatUTCTime(now.Add(-5 * time.Minute))
			case 1:
				// SQLite space format expired 2 minutes ago
				expStr = now.Add(-2 * time.Minute).UTC().Format("2006-01-02 15:04:05")
			default:
				expStr = now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)
			}
			s := expStr
			seeds = append(seeds, seedItem{code: code, expiresAt: &s})
		}
		rng.Shuffle(len(seeds), func(i, j int) { seeds[i], seeds[j] = seeds[j], seeds[i] })

		for _, si := range seeds {
			sum := sha256.Sum256([]byte(si.code))
			hash := hex.EncodeToString(sum[:])
			if _, err := store.DB.ExecContext(ctx, `
				INSERT INTO inventory_items (product_id, content, content_hash, order_no, expires_at, created_at)
				VALUES (?, ?, ?, '', ?, ?)
			`, prodID, si.code, hash, si.expiresAt, nowStr); err != nil {
				t.Fatalf("trial %d seed inventory: %v", ti, err)
			}
		}

		type orderMeta struct {
			id  int64
			qty int
		}
		orders := make([]orderMeta, ts.orderCount)
		for oi := 0; oi < ts.orderCount; oi++ {
			qty := 1 + rng.Intn(8) // random qty in 1..8
			r, err := store.DB.ExecContext(ctx, `
				INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
			`, accID, fmt.Sprintf("599000%02d%011d", ti, oi+1), prodID, fmt.Sprintf("buyer-%d", oi), fmt.Sprintf("conv-%d", oi),
				float64(qty)*10.0, qty, nowStr, nowStr, nowStr)
			if err != nil {
				t.Fatalf("trial %d insert order %d: %v", ti, oi, err)
			}
			oid, _ := r.LastInsertId()
			orders[oi] = orderMeta{id: oid, qty: qty}
		}

		var stockHookCalls atomic.Int64
		svc := fulfillment.NewService(store)
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }
		svc.StockChangeHook = func(_ context.Context, _ *db.Store, _ *notify.Service, _ int64) {
			stockHookCalls.Add(1)
		}

		type orderOutcome struct {
			meta orderMeta
			rec  *db.Fulfillment
			err  error
		}
		outcomes := make([]orderOutcome, ts.orderCount)
		var wg sync.WaitGroup
		wg.Add(ts.orderCount)
		for oi := 0; oi < ts.orderCount; oi++ {
			idx := oi
			go func() {
				defer wg.Done()
				rec, fErr := svc.Fulfill(ctx, orders[idx].id, fulfillment.FulfillOptions{})
				outcomes[idx] = orderOutcome{meta: orders[idx], rec: rec, err: fErr}
			}()
		}
		wg.Wait()
		fulfillment.FlushStockAlerts()

		deliveredQtySum := 0
		seenDeliveredKeys := make(map[string]int64)

		for _, out := range outcomes {
			if out.err == nil {
				if out.rec == nil || out.rec.Status != "delivered" {
					t.Fatalf("trial %d order %d nil err but rec=%+v", ti, out.meta.id, out.rec)
				}
				deliveredQtySum += out.meta.qty

				// Template formatting invariant: boilerplate appears strictly once
				if strings.Count(out.rec.DeliveredContent, "感谢购买") != 1 || strings.Count(out.rec.DeliveredContent, "祝使用愉快") != 1 {
					t.Fatalf("trial %d order %d template mangled: %q", ti, out.meta.id, out.rec.DeliveredContent)
				}
				if out.meta.qty == 1 && strings.Contains(out.rec.DeliveredContent, "1. ") {
					t.Fatalf("trial %d qty=1 should not prefix '1. ': %q", ti, out.rec.DeliveredContent)
				}

				// Verify DB claimed exact `qty` items for this order
				rows, qErr := store.Reader().QueryContext(ctx, `
					SELECT content FROM inventory_items WHERE order_id = ? ORDER BY id ASC
				`, out.meta.id)
				if qErr != nil {
					t.Fatalf("trial %d query order claimed items: %v", ti, qErr)
				}
				var claimed []string
				for rows.Next() {
					var c string
					_ = rows.Scan(&c)
					claimed = append(claimed, c)
				}
				_ = rows.Close()

				if len(claimed) != out.meta.qty {
					t.Fatalf("trial %d order %d (qty=%d) claimed %d items in DB", ti, out.meta.id, out.meta.qty, len(claimed))
				}
				for _, key := range claimed {
					if _, isExp := expiredSet[key]; isExp {
						t.Fatalf("trial %d EXPIRED KEY DELIVERED: %s in order %d", ti, key, out.meta.id)
					}
					if _, isValid := validSet[key]; !isValid {
						t.Fatalf("trial %d unknown key %s", ti, key)
					}
					if prevOrder, dup := seenDeliveredKeys[key]; dup {
						t.Fatalf("trial %d DUPLICATE KEY %s delivered to order %d and %d", ti, key, prevOrder, out.meta.id)
					}
					seenDeliveredKeys[key] = out.meta.id
					if !strings.Contains(out.rec.DeliveredContent, key) {
						t.Fatalf("trial %d order %d delivered_content missing key %s: %q", ti, out.meta.id, key, out.rec.DeliveredContent)
					}
				}
			} else {
				// Failed order MUST have claimed ZERO items (All-or-Nothing!)
				var orphanCnt int
				_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE order_id = ?`, out.meta.id).Scan(&orphanCnt)
				if orphanCnt != 0 {
					t.Fatalf("trial %d PARTIAL ORPHAN CLAIM: failed order %d (qty=%d) left %d claimed items! err=%v",
						ti, out.meta.id, out.meta.qty, orphanCnt, out.err)
				}
				wantPrefix := fmt.Sprintf("库存不足：需 %d 件，当前可用 ", out.meta.qty)
				if !strings.Contains(out.err.Error(), wantPrefix) {
					t.Fatalf("trial %d unexpected error format for order %d: got %q, want substring %q",
						ti, out.meta.id, out.err.Error(), wantPrefix)
				}
			}
		}

		// Verify remaining unexpired stock + deliveredQtySum == ts.validStock
		checkNowStr := db.FormatUTCTime(db.NowUTC())
		var remainingUnexpired int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE product_id = ? AND consumed_at IS NULL AND `+db.StockUnexpiredCond,
			prodID, checkNowStr,
		).Scan(&remainingUnexpired); err != nil {
			t.Fatalf("trial %d count remaining unexpired: %v", ti, err)
		}
		if deliveredQtySum+remainingUnexpired != ts.validStock {
			t.Fatalf("trial %d CONSERVATION VIOLATED: delivered=%d + remaining_unexpired=%d != initial_unexpired=%d",
				ti, deliveredQtySum, remainingUnexpired, ts.validStock)
		}

		// Verify ZERO expired items were marked consumed
		var expiredConsumed int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE product_id = ? AND consumed_at IS NOT NULL AND `+db.StockExpiredCond,
			prodID, checkNowStr,
		).Scan(&expiredConsumed); err != nil {
			t.Fatalf("trial %d count expired consumed: %v", ti, err)
		}
		if expiredConsumed != 0 {
			t.Fatalf("trial %d EXPIRED ITEMS CONSUMED: %d", ti, expiredConsumed)
		}

		if ts.orderCount > 0 && stockHookCalls.Load() == 0 {
			t.Fatalf("trial %d expected NotifyStockChange hook to fire", ti)
		}
		_ = store.Close()
	}
}

// TestProp_SupplierAndWebhookMultiQtyPartialRetryIdempotency verifies:
//  1. Exact qty=3 regression: when upstream call 2/3 fails once on network/502 error,
//     retrying the order ONLY calls upstream for #2 and #3 (NEVER double-buying #1),
//     total upstream charges == 3, and cost_cny sums all 3 items accurately.
//  2. Randomized property across qty in 2..6 and injected failure slot k in 1..qty.
//  3. Native batch_quantity:true supplier mode passes quantity=qty in 1 call.
//  4. Webhook mode qty=4 partial retry (call 3/4 fails once -> retry calls #3 and #4 only).
func TestProp_SupplierAndWebhookMultiQtyPartialRetryIdempotency(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(2026120503))

	type subCase struct {
		qty     int
		failIdx int // 1-indexed sub-item that fails on its first attempt
	}
	cases := []subCase{
		{qty: 3, failIdx: 2}, // Explicit requirement: call 2/3 fails once -> retry buys #2 & #3, total charges == 3
	}
	for i := 0; i < 10; i++ {
		q := 2 + rng.Intn(5) // 2..6
		cases = append(cases, subCase{
			qty:     q,
			failIdx: 1 + rng.Intn(q),
		})
	}

	for ci, tc := range cases {
		var (
			mu              sync.Mutex
			purchaseCalls   int
			chargedOrders   int
			idemAttemptCnt  = make(map[string]int)
			idemChargedKeys = make(map[string]string)
		)

		supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/products/ZOOM-1M":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":      "ZOOM-1M",
					"name":    "Zoom Pro 1M",
					"price":   0.95,
					"stock":   50,
					"inStock": true,
				})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
				idem := r.Header.Get("Idempotency-Key")
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				purchaseCalls++
				idemAttemptCnt[idem]++
				attempt := idemAttemptCnt[idem]
				wantFailKey := suppliers.MakeSlotIdempotencyKey(fmt.Sprintf("ORD-SUP-%d", ci), fmt.Sprintf("SKU-SUP-%d", ci), tc.failIdx)
				if idem == wantFailKey && attempt == 1 {
					mu.Unlock()
					w.WriteHeader(http.StatusBadGateway)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "upstream temporary gateway timeout"})
					return
				}
				if existingKey, dup := idemChargedKeys[idem]; dup {
					mu.Unlock()
					t.Errorf("case %d DOUBLE CHARGE on idempotency key %s (already issued %s)", ci, idem, existingKey)
					return
				}
				chargedOrders++
				seq := chargedOrders
				card := fmt.Sprintf("SUP-CARD-%d-%d", ci, seq)
				idemChargedKeys[idem] = card
				mu.Unlock()

				_ = json.NewEncoder(w).Encode(map[string]any{
					"orderId": fmt.Sprintf("UP-%d-%d", ci, seq),
					"status":  "completed",
					"key":     card,
					"cost":    0.95,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))

		store, err := db.Open(ctx, filepath.Join(t.TempDir(), fmt.Sprintf("sup_%d.db", ci)))
		if err != nil {
			supSrv.Close()
			t.Fatalf("open db: %v", err)
		}
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		nowStr := db.FormatUTCTime(db.NowUTC())

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-sup', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()

		supCfg := `{
			"currency": "USD",
			"fx": 7.1,
			"auth": {"type": "header", "name": "X-API-Key"},
			"product": {"path": "/v1/products/{upstream_sku}"},
			"order": {
				"path": "/v1/orders",
				"method": "POST",
				"body": {"productId": "{upstream_sku}", "quantity": "{quantity}"},
				"order_id_path": "orderId",
				"content_path": "key",
				"cost_path": "cost"
			}
		}`
		res, err = store.DB.ExecContext(ctx, `
			INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
			VALUES (?, 'generic_http', ?, 'secret-key-12345', ?, 1, ?, ?)
		`, fmt.Sprintf("Sup-%d", ci), supSrv.URL, supCfg, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert supplier: %v", err)
		}
		supID, _ := res.LastInsertId()

		res, err = store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, margin_guard, active, created_at, updated_at)
			VALUES (?, 'Zoom Pro', 'supplier', '您的激活码：\n{{codes}}', ?, 'ZOOM-1M', 1, 1, ?, ?)
		`, fmt.Sprintf("SKU-SUP-%d", ci), supID, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert product: %v", err)
		}
		prodID, _ := res.LastInsertId()

		orderNo := fmt.Sprintf("ORD-SUP-%d", ci)
		res, err = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'b1', 'c1', ?, ?, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, orderNo, prodID, float64(tc.qty)*39.90, tc.qty, nowStr, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert order: %v", err)
		}
		orderID, _ := res.LastInsertId()

		svc := fulfillment.NewService(store)
		svc.SupplierOpts = []suppliers.BuildOption{
			suppliers.WithHTTPClient(supSrv.Client()),
			suppliers.WithAllowPrivate(true),
		}
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

		// Attempt 1: items 1..(failIdx-1) succeed and persist; failIdx fails once!
		rec1, err1 := svc.Fulfill(ctx, orderID, fulfillment.FulfillOptions{})
		if err1 == nil || rec1 == nil || rec1.Status != "failed" {
			t.Fatalf("case %d expected attempt 1 failure at item %d/%d, got rec=%+v err=%v", ci, tc.failIdx, tc.qty, rec1, err1)
		}
		mu.Lock()
		if chargedOrders != tc.failIdx-1 {
			t.Fatalf("case %d after attempt 1 expected %d charged items, got %d", ci, tc.failIdx-1, chargedOrders)
		}
		for prev := 1; prev < tc.failIdx; prev++ {
			k := suppliers.MakeSlotIdempotencyKey(orderNo, fmt.Sprintf("SKU-SUP-%d", ci), prev)
			if idemAttemptCnt[k] != 1 {
				t.Fatalf("case %d expected 1 call for %s on attempt 1, got %d", ci, k, idemAttemptCnt[k])
			}
		}
		mu.Unlock()

		// Attempt 2 (ForceRetry): MUST skip 1..(failIdx-1) and ONLY purchase failIdx..qty!
		rec2, err2 := svc.Fulfill(ctx, orderID, fulfillment.FulfillOptions{ForceRetry: true})
		if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
			t.Fatalf("case %d retry failed: rec=%+v err=%v", ci, rec2, err2)
		}

		mu.Lock()
		if chargedOrders != tc.qty {
			t.Fatalf("case %d TOTAL UPSTREAM CHARGES = %d, want %d", ci, chargedOrders, tc.qty)
		}
		// Total HTTP POST /orders attempts == qty + 1 (only failIdx was attempted twice)
		if purchaseCalls != tc.qty+1 {
			t.Fatalf("case %d total purchase HTTP calls = %d, want %d", ci, purchaseCalls, tc.qty+1)
		}
		for i := 1; i <= tc.qty; i++ {
			k := suppliers.MakeSlotIdempotencyKey(orderNo, fmt.Sprintf("SKU-SUP-%d", ci), i)
			wantAttempts := 1
			if i == tc.failIdx {
				wantAttempts = 2
			}
			if idemAttemptCnt[k] != wantAttempts {
				t.Fatalf("case %d sub-key %s attempts=%d want=%d", ci, k, idemAttemptCnt[k], wantAttempts)
			}
			card := idemChargedKeys[k]
			if !strings.Contains(rec2.DeliveredContent, card) {
				t.Fatalf("case %d delivered content missing %s: %q", ci, card, rec2.DeliveredContent)
			}
		}
		mu.Unlock()

		// Cost sum check: each $0.95 * 7.1 = ¥6.75 -> total = 6.75 * qty
		wantCost := suppliers.Round2(6.75 * float64(tc.qty))
		if rec2.CostCNY == nil || math.Abs(*rec2.CostCNY-wantCost) > 1e-6 {
			t.Fatalf("case %d cost_cny=%v want %.2f", ci, rec2.CostCNY, wantCost)
		}

		// Attempt 3: terminal idempotency -> 0 extra upstream calls!
		if _, err3 := svc.Fulfill(ctx, orderID, fulfillment.FulfillOptions{ForceRetry: true}); err3 != nil {
			t.Fatalf("case %d post-delivery retry err: %v", ci, err3)
		}
		mu.Lock()
		if purchaseCalls != tc.qty+1 || chargedOrders != tc.qty {
			t.Fatalf("case %d post-delivery retry triggered extra upstream calls!", ci)
		}
		mu.Unlock()

		_ = store.Close()
		supSrv.Close()
	}

	// Sub-test B: Native batch quantity mode (`batch_quantity: true`) + Webhook partial retry
	t.Run("NativeBatchSupplierAndWebhookPartialRetry", func(t *testing.T) {
		var batchCalls atomic.Int32
		var gotBatchQty atomic.Int32
		var whAttempts sync.Map
		var whCharges atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/batch/products/B1":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "B1", "name": "BatchSKU", "price": 2.0, "stock": 20, "inStock": true})
			case "/batch/orders":
				batchCalls.Add(1)
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				if q, ok := suppliers.ToFloat(b["quantity"]); ok {
					gotBatchQty.Store(int32(q))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orderId": "BATCH-UP-1",
					"keys":    []string{"BK-1", "BK-2", "BK-3"},
					"cost":    6.0,
				})
			case "/webhook/fulfill":
				idem := r.Header.Get("Idempotency-Key")
				cntAny, _ := whAttempts.LoadOrStore(idem, new(atomic.Int32))
				attempt := cntAny.(*atomic.Int32).Add(1)
				if idem == "xy-ORD-WH-4-SKU-WH-3" && attempt == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"ok":false,"error":"temporary outage"}`))
					return
				}
				n := whCharges.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                true,
					"external_order_id": fmt.Sprintf("WH-%d", n),
					"content":           fmt.Sprintf("WH-KEY-%d", n),
					"cost_cny":          3.50,
				})
			}
		}))
		defer srv.Close()

		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		nowStr := db.FormatUTCTime(db.NowUTC())

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-bw', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()

		supCfg := `{
			"currency": "CNY",
			"fx": 1,
			"auth": {"type": "none"},
			"product": {"path": "/batch/products/{upstream_sku}"},
			"order": {
				"path": "/batch/orders",
				"method": "POST",
				"body": {"sku": "{upstream_sku}", "quantity": "{quantity}"},
				"order_id_path": "orderId",
				"content_multi_path": "keys",
				"cost_path": "cost"
			}
		}`
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('BatchSup', 'generic_http', ?, '', ?, 1, ?, ?)`,
			srv.URL, supCfg, nowStr, nowStr)
		supID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, supplier_params_json, active, created_at, updated_at) VALUES ('SKU-BATCH', 'BatchProd', 'supplier', '{{codes}}', ?, 'B1', '{"batch_quantity":true}', 1, ?, ?)`,
			supID, nowStr, nowStr)
		batchProdID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-BATCH-3', ?, 'b1', 'c1', 30, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
			accID, batchProdID, nowStr, nowStr, nowStr)
		batchOrderID, _ := res.LastInsertId()

		svc := fulfillment.NewService(store)
		svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

		bRec, bErr := svc.Fulfill(ctx, batchOrderID, fulfillment.FulfillOptions{})
		if bErr != nil || bRec.Status != "delivered" {
			t.Fatalf("native batch fulfill failed: %v", bErr)
		}
		if batchCalls.Load() != 1 || gotBatchQty.Load() != 3 {
			t.Fatalf("expected 1 native batch call with qty=3, got calls=%d qty=%d", batchCalls.Load(), gotBatchQty.Load())
		}
		if !strings.Contains(bRec.DeliveredContent, "1. BK-1\n2. BK-2\n3. BK-3") {
			t.Fatalf("unexpected native batch formatted content: %q", bRec.DeliveredContent)
		}

		// Webhook partial retry (qty=4, #3 fails once)
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, webhook_url, webhook_method, active, created_at, updated_at) VALUES ('SKU-WH', 'WHProd', 'webhook', '{{codes}}', ?, 'POST', 1, ?, ?)`,
			srv.URL+"/webhook/fulfill", nowStr, nowStr)
		whProdID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-WH-4', ?, 'b1', 'c1', 40, 4, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
			accID, whProdID, nowStr, nowStr, nowStr)
		whOrderID, _ := res.LastInsertId()

		if _, err := svc.Fulfill(ctx, whOrderID, fulfillment.FulfillOptions{}); err == nil {
			t.Fatalf("expected webhook attempt 1 failure on #3/4")
		}
		if whCharges.Load() != 2 {
			t.Fatalf("expected 2 webhook charges after #3 failure, got %d", whCharges.Load())
		}
		whRec, err := svc.Fulfill(ctx, whOrderID, fulfillment.FulfillOptions{ForceRetry: true})
		if err != nil || whRec.Status != "delivered" {
			t.Fatalf("webhook retry failed: %v", err)
		}
		if whCharges.Load() != 4 {
			t.Fatalf("expected total 4 webhook charges after retry, got %d", whCharges.Load())
		}
		if whRec.CostCNY == nil || math.Abs(*whRec.CostCNY-14.0) > 1e-6 {
			t.Fatalf("expected webhook summed cost_cny=14.00, got %v", whRec.CostCNY)
		}
	})
}

// TestProp_MultiSpecSKURouting tests 200+ randomized SKU spec routing queries against
// reference specification oracle (`priority DESC, len(spec_keyword) DESC`, item-specific vs wildcard,
// active/enabled filtering, multi-spec title disambiguation, and item-binding fallback).
func TestProp_MultiSpecSKURouting(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(2026120504))

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	nowStr := db.FormatUTCTime(db.NowUTC())

	var accIDs []int64
	for a := 1; a <= 2; a++ {
		r, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES (?, ?, 1, 1, ?, ?)`,
			fmt.Sprintf("acc-%d", a), fmt.Sprintf("Shop%d", a), nowStr, nowStr)
		id, _ := r.LastInsertId()
		accIDs = append(accIDs, id)
	}

	type refProd struct {
		id     int64
		active bool
	}
	prods := make([]refProd, 8)
	for i := 0; i < 8; i++ {
		active := i != 7 // product #7 is inactive
		actInt := 1
		if !active {
			actInt = 0
		}
		r, _ := store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES (?, ?, 'text', 'OK', ?, ?, ?)`,
			fmt.Sprintf("P-%d", i), fmt.Sprintf("Product %d", i), actInt, nowStr, nowStr)
		pid, _ := r.LastInsertId()
		prods[i] = refProd{id: pid, active: active}
	}

	// Bind item "ITEM-MULTI" to default fallback product prods[0]
	fallbackPID := prods[0].id
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, status, synced_at, created_at, updated_at)
		VALUES (?, ?, 'ITEM-MULTI', 'Zoom Pro 月卡/季卡/年卡 自动发货', 'online', ?, ?, ?)
	`, accIDs[0], fallbackPID, nowStr, nowStr, nowStr)

	keywords := []string{"月卡", "独享月卡", "季卡", "Pro 独享季卡", "年卡", "VIP年卡", "Team版", "Enterprise"}
	itemChoices := []string{"", "ITEM-MULTI", "ITEM-OTHER"}

	for trial := 0; trial < 40; trial++ {
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM product_spec_mappings`)

		type ruleOracle struct {
			id             int64
			accountID      int64
			platformItemID string
			keyword        string
			productID      int64
			productActive  bool
			priority       int
			enabled        bool
		}
		numRules := 4 + rng.Intn(8)
		var rules []ruleOracle
		for r := 0; r < numRules; r++ {
			accChoice := int64(0)
			if rng.Intn(3) == 0 {
				accChoice = accIDs[rng.Intn(len(accIDs))]
			}
			itemID := itemChoices[rng.Intn(len(itemChoices))]
			kw := keywords[rng.Intn(len(keywords))]
			p := prods[1+rng.Intn(len(prods)-1)]
			prio := rng.Intn(6) * 5
			en := rng.Intn(5) != 0
			enInt := 0
			if en {
				enInt = 1
			}
			res, err := store.DB.ExecContext(ctx, `
				INSERT INTO product_spec_mappings (account_id, platform_item_id, spec_keyword, product_id, priority, enabled, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`, accChoice, itemID, kw, p.id, prio, enInt, nowStr)
			if err != nil {
				t.Fatalf("insert mapping: %v", err)
			}
			mid, _ := res.LastInsertId()
			rules = append(rules, ruleOracle{
				id:             mid,
				accountID:      accChoice,
				platformItemID: itemID,
				keyword:        kw,
				productID:      p.id,
				productActive:  p.active,
				priority:       prio,
				enabled:        en,
			})
		}

		// Reference oracle evaluator
		oracleMatch := func(accID int64, itemID, skuSpec, itemTitle string) *int64 {
			var active []ruleOracle
			for _, rl := range rules {
				if !rl.enabled || !rl.productActive {
					continue
				}
				if rl.accountID != 0 && rl.accountID != accID {
					continue
				}
				if rl.platformItemID != "" && rl.platformItemID != itemID {
					continue
				}
				active = append(active, rl)
			}
			sort.Slice(active, func(i, j int) bool {
				a, b := active[i], active[j]
				if a.priority != b.priority {
					return a.priority > b.priority
				}
				la, lb := len([]rune(a.keyword)), len([]rune(b.keyword))
				if la != lb {
					return la > lb
				}
				ai := a.platformItemID != "" && a.platformItemID == itemID
				bi := b.platformItemID != "" && b.platformItemID == itemID
				if ai != bi {
					return ai
				}
				aa := a.accountID > 0 && a.accountID == accID
				ba := b.accountID > 0 && b.accountID == accID
				if aa != ba {
					return aa
				}
				return a.id < b.id
			})
			if strings.TrimSpace(skuSpec) != "" {
				ls := strings.ToLower(strings.TrimSpace(skuSpec))
				for _, rl := range active {
					if strings.Contains(ls, strings.ToLower(rl.keyword)) {
						v := rl.productID
						return &v
					}
				}
			}
			if strings.TrimSpace(itemTitle) != "" {
				lt := strings.ToLower(strings.TrimSpace(itemTitle))
				for _, rl := range active {
					if strings.Contains(lt, strings.ToLower(rl.keyword)) {
						v := rl.productID
						return &v
					}
				}
			}
			if accID == accIDs[0] && itemID == "ITEM-MULTI" {
				v := fallbackPID
				return &v
			}
			return nil
		}

		specSamples := []string{
			"",
			"时长: 月卡",
			"套餐: 独享月卡",
			"PRO 独享季卡 / 自动发",
			"vip年卡",
			"enterprise 企业授权",
			"未知自定义规格",
		}
		titleSamples := []string{
			"Zoom Pro 月卡/季卡/年卡 自动发货",
			"普通单规格商品",
			"专拍 Team版 链接",
		}

		for q := 0; q < 6; q++ {
			accID := accIDs[rng.Intn(len(accIDs))]
			itemID := itemChoices[rng.Intn(len(itemChoices))]
			spec := specSamples[rng.Intn(len(specSamples))]
			title := titleSamples[rng.Intn(len(titleSamples))]

			got := xianyu.MatchProductIDForOrder(ctx, store, accID, itemID, spec, title)
			want := oracleMatch(accID, itemID, spec, title)

			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				var gv, wv int64
				if got != nil {
					gv = *got
				}
				if want != nil {
					wv = *want
				}
				t.Fatalf("trial %d query %d mismatch (acc=%d item=%q spec=%q title=%q): got=%d want=%d",
					trial, q, accID, itemID, spec, title, gv, wv)
			}
		}
	}
}

// TestXianyuAndChannels_MultiQtyAndSKUSpecEndToEnd verifies MTOP order extraction/persistence
// (`itemVO.skuText`, `skuProps`, `buyAmount`) and SellAuth, Digiseller, and Inbound multi-qty
// + multi-spec fulfillment end-to-end.
func TestXianyuAndChannels_MultiQtyAndSKUSpecEndToEnd(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('xy-seller', 'XianyuShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('ZOOM-MONTH', 'Zoom 月卡', 'stock', '{{codes}}', 1, ?, ?)`, nowStr, nowStr)
	monthPID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('ZOOM-QUARTER', 'Zoom 季卡', 'stock', '{{codes}}', 1, ?, ?)`, nowStr, nowStr)
	quarterPID, _ := res.LastInsertId()

	for k := 1; k <= 10; k++ {
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, monthPID, fmt.Sprintf("M-KEY-%d", k), nowStr)
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, quarterPID, fmt.Sprintf("Q-KEY-%d", k), nowStr)
	}

	// Bind platform item to default monthPID, and add spec mapping "季卡" -> quarterPID
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, status, synced_at, created_at, updated_at) VALUES (?, ?, '880011', 'Zoom 月卡/季卡', 'online', ?, ?, ?)`,
		accID, monthPID, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO product_spec_mappings (account_id, platform_item_id, spec_keyword, product_id, priority, enabled, created_at) VALUES (0, '', '季卡', ?, 10, 1, ?)`,
		quarterPID, nowStr)

	// 1. Xianyu MTOP order with JSON skuProps + string buyAmount="×3"
	rawMTOP := map[string]any{
		"commonData": map[string]any{
			"orderId":     "5127635378241019991",
			"itemId":      "880011",
			"sessionId":   "conv-xy-1@goofish",
			"orderStatus": "等待卖家发货",
		},
		"itemVO": map[string]any{
			"title":     "Zoom 月卡/季卡",
			"skuProps":  `[{"propName":"套餐","valueName":"Pro 独享季卡"}]`,
			"buyAmount": "×3",
		},
		"buyerInfoVO": map[string]any{
			"buyerId":   "b-999",
			"buyerNick": "测试买家",
		},
		"priceVO": map[string]any{
			"actualPayFee": "89.70",
		},
	}
	node := xianyu.NormalizeOrderNode(rawMTOP, "")
	if node.Quantity != 3 || !strings.Contains(node.SKUSpec, "Pro 独享季卡") {
		t.Fatalf("unexpected NormalizeOrderNode: qty=%d spec=%q", node.Quantity, node.SKUSpec)
	}
	ord, shouldFulfill, err := xianyu.UpsertSyncedOrder(ctx, store, accID, node, "live", false)
	if err != nil || !shouldFulfill || ord.ProductID == nil || *ord.ProductID != quarterPID {
		t.Fatalf("UpsertSyncedOrder failed to route spec: ord=%+v should=%v err=%v", ord, shouldFulfill, err)
	}

	svc := fulfillment.NewService(store)
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	xyRec, err := svc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{})
	if err != nil || xyRec.Status != "delivered" {
		t.Fatalf("Xianyu multi-qty/spec fulfill failed: %v", err)
	}
	if xyRec.DeliveredContent != "1. Q-KEY-1\n2. Q-KEY-2\n3. Q-KEY-3" {
		t.Fatalf("unexpected Xianyu multi-qty content: %q", xyRec.DeliveredContent)
	}

	// 2. SellAuth channel webhook with variant={"name":"季卡"} and quantity=2
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at) VALUES ('sellauth', 'SA', 'sellauth', 1, 'sa-secret', '{"product_map":{"101":"ZOOM-MONTH"}}', ?, ?)`, nowStr, nowStr)
	saBody, _ := json.Marshal(map[string]any{
		"invoice_id": "INV-9001",
		"product_id": 101,
		"variant":    map[string]any{"name": "独享季卡"},
		"quantity":   2,
		"amount":     20.0,
		"currency":   "CNY",
		"email":      "buyer@example.com",
	})
	mac := hmac.New(sha256.New, []byte("sa-secret"))
	mac.Write(saBody)
	saHdr := http.Header{}
	saHdr.Set("X-SellAuth-Signature", hex.EncodeToString(mac.Sum(nil)))

	saRes, err := channels.HandleSellAuthWebhook(ctx, store, svc, "sellauth", saHdr, saBody)
	if err != nil || saRes.ProductID != quarterPID || saRes.DeliveredContent != "1. Q-KEY-4\n2. Q-KEY-5" {
		t.Fatalf("SellAuth multi-qty/spec failed: res=%+v err=%v", saRes, err)
	}

	// 3. Digiseller channel redeem with options=[{"name":"规格","value":"季卡"}] and cnt_goods=2
	digiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/apilogin") {
			_ = json.NewEncoder(w).Encode(map[string]any{"retval": 0, "token": "tok-1"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"retval":    0,
			"inv":       778899,
			"id_goods":  555,
			"amount":    19.9,
			"type_curr": "CNY",
			"email":     "dg@example.com",
			"cnt_goods": 2,
			"options":   []map[string]any{{"name": "套餐", "value": "季卡"}},
		})
	}))
	defer digiSrv.Close()

	_, _ = store.DB.ExecContext(ctx, `INSERT INTO channel_configs (code, name, kind, enabled, api_key, config_json, created_at, updated_at) VALUES ('digiseller', 'DG', 'digiseller', 1, 'dg-key', '{"seller_id":1234,"product_map":{"555":"ZOOM-MONTH"}}', ?, ?)`, nowStr, nowStr)
	dgCli := &channels.DigisellerClient{BaseURL: digiSrv.URL, HTTPClient: digiSrv.Client()}
	dgRes, err := channels.HandleDigisellerRedeem(ctx, store, svc, dgCli, "digiseller", "UCODE1234567890AB", "", "")
	if err != nil || dgRes.ProductID != quarterPID || dgRes.DeliveredContent != "1. Q-KEY-6\n2. Q-KEY-7" {
		t.Fatalf("Digiseller multi-qty/spec failed: res=%+v err=%v", dgRes, err)
	}

	// 4. Inbound generic channel with sku_spec="季卡" and quantity=2
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at) VALUES ('faka', 'Faka', 'inbound', 1, 'in-tok', '{}', ?, ?)`, nowStr, nowStr)
	inBody, _ := json.Marshal(map[string]any{
		"order_no": "FK-1001",
		"sku_code": "ZOOM-MONTH",
		"sku_spec": "季卡",
		"quantity": 2,
		"amount":   39.8,
		"email":    "fk@example.com",
	})
	inHdr := http.Header{}
	inHdr.Set("Authorization", "Bearer in-tok")
	inRes, err := channels.HandleInboundWebhook(ctx, store, svc, "faka", inHdr, inBody)
	if err != nil || inRes.ProductID != quarterPID || inRes.DeliveredContent != "1. Q-KEY-8\n2. Q-KEY-9" {
		t.Fatalf("Inbound multi-qty/spec failed: res=%+v err=%v", inRes, err)
	}
}

// TestAPI_SpecMappingsCRUDAndOrderSKUSpecDTO exercises /api/spec-mappings CRUD and
// verifies sku_spec & quantity on GET /api/orders and GET /api/orders/{id}.
func TestAPI_SpecMappingsCRUDAndOrderSKUSpecDTO(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('api-acc', 'APIShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('P-YEAR', 'Zoom 年卡', 'text', 'OK', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, sku_spec, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, '5127635378241017777', ?, '99001', 'Zoom 会员', '独享年卡', 'b1', 'c1', 199.0, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
		accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	cfg := config.DefaultSettings()
	cfg.APIToken = "test_spec_api_token"
	cfg.DataDir = t.TempDir()
	srv := api.NewServer(cfg, store, nil)
	router := srv.Router()

	callAPI := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body bytes.Buffer
		if payload != nil {
			_ = json.NewEncoder(&body).Encode(payload)
		}
		req := httptest.NewRequest(method, path, &body)
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 1. POST /api/spec-mappings
	wCreate := callAPI(http.MethodPost, "/api/spec-mappings", map[string]any{
		"account_id":       accID,
		"platform_item_id": "99001",
		"spec_keyword":     "年卡",
		"product_id":       prodID,
		"priority":         20,
		"enabled":          true,
	})
	if wCreate.Code != http.StatusOK {
		t.Fatalf("POST /api/spec-mappings = %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(wCreate.Body.Bytes(), &created)
	mapID := int64(created["id"].(float64))
	if created["spec_keyword"] != "年卡" || created["product_name"] != "Zoom 年卡" {
		t.Fatalf("unexpected created DTO: %+v", created)
	}

	// 2. PUT /api/spec-mappings/{id}
	wPut := callAPI(http.MethodPut, fmt.Sprintf("/api/spec-mappings/%d", mapID), map[string]any{
		"spec_keyword": "独享年卡",
		"priority":     30,
	})
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/spec-mappings/%d = %d: %s", mapID, wPut.Code, wPut.Body.String())
	}

	// 3. GET /api/spec-mappings
	wList := callAPI(http.MethodGet, "/api/spec-mappings", nil)
	if wList.Code != http.StatusOK {
		t.Fatalf("GET /api/spec-mappings = %d", wList.Code)
	}
	var listed []map[string]any
	_ = json.Unmarshal(wList.Body.Bytes(), &listed)
	if len(listed) != 1 || listed[0]["spec_keyword"] != "独享年卡" || int(listed[0]["priority"].(float64)) != 30 {
		t.Fatalf("unexpected listed mappings: %+v", listed)
	}

	// 4. GET /api/orders?q=独享年卡 & GET /api/orders/{id}
	wOrders := callAPI(http.MethodGet, "/api/orders?q=%E7%8B%AC%E4%BA%AB%E5%B9%B4%E5%8D%A1", nil)
	if wOrders.Code != http.StatusOK {
		t.Fatalf("GET /api/orders = %d: %s", wOrders.Code, wOrders.Body.String())
	}
	var ordersList []map[string]any
	_ = json.Unmarshal(wOrders.Body.Bytes(), &ordersList)
	if len(ordersList) != 1 || ordersList[0]["sku_spec"] != "独享年卡" || int(ordersList[0]["quantity"].(float64)) != 3 {
		t.Fatalf("unexpected orders list DTO: %+v", ordersList)
	}

	wOrd := callAPI(http.MethodGet, fmt.Sprintf("/api/orders/%d", orderID), nil)
	if wOrd.Code != http.StatusOK {
		t.Fatalf("GET /api/orders/%d = %d", orderID, wOrd.Code)
	}
	var singleOrd map[string]any
	_ = json.Unmarshal(wOrd.Body.Bytes(), &singleOrd)
	if singleOrd["sku_spec"] != "独享年卡" || int(singleOrd["quantity"].(float64)) != 3 {
		t.Fatalf("unexpected single order DTO: %+v", singleOrd)
	}

	// 5. DELETE /api/spec-mappings/{id}
	wDel := callAPI(http.MethodDelete, fmt.Sprintf("/api/spec-mappings/%d", mapID), nil)
	if wDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/spec-mappings/%d = %d", mapID, wDel.Code)
	}
}
