package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// Server wires all REST API, webhook, media, MCP, and SPA routes.
type Server struct {
	Cfg           *config.Settings
	Store         *db.Store
	FulfillSvc    *fulfillment.Service
	RedeemSvc     *channels.RedeemService
	NotifySvc     *notify.Service
	RiskGuard     *xianyu.RiskGuard
	ConnMgr       *xianyu.ConnectionManager
	Watchdog      *watchdog.Watchdog
	DigisellerCli *channels.DigisellerClient
	WebFS         fs.FS
	MCPHandler    http.Handler
	SupplierOpts  []suppliers.BuildOption

	touchMu     sync.Mutex
	lastTouchAt map[int64]time.Time
	touchSem    chan struct{}

	readCache *jsonTTLCache

	watchdogMu     sync.RWMutex
	watchdogState  WatchdogStatusResp
	watchdogActive bool

	chatSyncMu     sync.Mutex
	chatSyncCancel map[int64]context.CancelFunc
}

// Options configures optional dependencies when constructing a Server.
type Options struct {
	WebFS         fs.FS
	MCPHandler    http.Handler
	ConnMgr       *xianyu.ConnectionManager
	RiskGuard     *xianyu.RiskGuard
	NotifySvc     *notify.Service
	FulfillSvc    *fulfillment.Service
	RedeemSvc     *channels.RedeemService
	DigisellerCli *channels.DigisellerClient
	SupplierOpts  []suppliers.BuildOption
}

// NewServer constructs a fully wired API Server.
func NewServer(cfg *config.Settings, store *db.Store, opts *Options) *Server {
	if opts == nil {
		opts = &Options{}
	}
	notifySvc := opts.NotifySvc
	if notifySvc == nil {
		notifySvc = notify.NewService(store)
	}
	riskGuard := opts.RiskGuard
	if riskGuard == nil {
		riskGuard = xianyu.NewRiskGuard(time.Duration(cfg.MutationMinIntervalSec*float64(time.Second)), func(ctx context.Context, event, title, markdown string) {
			notifySvc.Send(ctx, event, title, markdown, false)
		})
	}
	fulfillSvc := opts.FulfillSvc
	if fulfillSvc == nil {
		fulfillSvc = fulfillment.NewService(store)
		fulfillSvc.SupplierOpts = opts.SupplierOpts
		fulfillSvc.Notify = func(ctx context.Context, event, title, markdown string) error {
			notifySvc.Send(ctx, event, title, markdown, false)
			return nil
		}
	}
	if fulfillSvc.Notifier == nil {
		fulfillSvc.Notifier = notifySvc
	}
	redeemSvc := opts.RedeemSvc
	if redeemSvc == nil {
		redeemSvc = channels.NewRedeemService(store, fulfillSvc)
	}

	s := &Server{
		Cfg:            cfg,
		Store:          store,
		FulfillSvc:     fulfillSvc,
		RedeemSvc:      redeemSvc,
		NotifySvc:      notifySvc,
		RiskGuard:      riskGuard,
		ConnMgr:        opts.ConnMgr,
		DigisellerCli:  opts.DigisellerCli,
		WebFS:          opts.WebFS,
		MCPHandler:     opts.MCPHandler,
		SupplierOpts:   opts.SupplierOpts,
		lastTouchAt:    make(map[int64]time.Time),
		touchSem:       make(chan struct{}, 8),
		readCache:      newJSONTTLCache(),
		chatSyncCancel: make(map[int64]context.CancelFunc),
		watchdogState: WatchdogStatusResp{
			Enabled:     true,
			Running:     false,
			IntervalSec: 300,
			Results:     []WatchdogProductCheckResp{},
		},
	}

	// Wire fulfillment callbacks if not already provided.
	if fulfillSvc.SendMessage == nil && s.ConnMgr != nil {
		fulfillSvc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
			return s.ConnMgr.SendText(ctx, accountID, conversationID, buyerID, text)
		}
	}
	if fulfillSvc.ConfirmShipment == nil {
		fulfillSvc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
			res := xianyu.ConfirmVirtualShipment(ctx, account.Cookie, orderNo, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, account.ID),
			})
			if !res.Success {
				return fmt.Errorf("%s", res.Message)
			}
			return nil
		}
	}
	if fulfillSvc.ResolveProduct == nil {
		fulfillSvc.ResolveProduct = func(ctx context.Context, order *db.Order) (*int64, error) {
			if order == nil {
				return nil, nil
			}
			var skuSpec string
			if order.ID > 0 && store != nil && store.Reader() != nil {
				_ = store.Reader().QueryRowContext(ctx, `SELECT COALESCE(sku_spec, '') FROM orders WHERE id = ?`, order.ID).Scan(&skuSpec)
			}
			return xianyu.MatchProductIDForOrder(ctx, store, order.AccountID, order.ItemID, skuSpec, order.ItemTitle), nil
		}
	}
	if fulfillSvc.ResolveConversation == nil {
		fulfillSvc.ResolveConversation = func(ctx context.Context, account *db.Account, order *db.Order) (string, error) {
			if order == nil || store == nil || store.DB == nil {
				return "", nil
			}
			var cid string
			if order.OrderNo != "" {
				if err := store.Reader().QueryRowContext(ctx, `
					SELECT conversation_id FROM chat_conversations
					WHERE account_id = ? AND order_no = ? AND TRIM(conversation_id) != ''
					ORDER BY id DESC LIMIT 1
				`, order.AccountID, order.OrderNo).Scan(&cid); err == nil && strings.TrimSpace(cid) != "" {
					return strings.TrimSpace(cid), nil
				}
			}
			if order.BuyerID != "" {
				if err := store.Reader().QueryRowContext(ctx, `
					SELECT conversation_id FROM chat_conversations
					WHERE account_id = ? AND buyer_id = ? AND TRIM(conversation_id) != ''
					ORDER BY last_message_at DESC, id DESC LIMIT 1
				`, order.AccountID, order.BuyerID).Scan(&cid); err == nil && strings.TrimSpace(cid) != "" {
					return strings.TrimSpace(cid), nil
				}
			}
			if s.ConnMgr != nil && order.BuyerID != "" {
				return s.ConnMgr.CreateSingleConversation(ctx, order.AccountID, order.BuyerID, order.ItemID, order.OrderNo)
			}
			return "", nil
		}
	}

	s.Watchdog = &watchdog.Watchdog{
		Store:        store,
		SupplierOpts: opts.SupplierOpts,
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			cookie, err := s.getAccountCookie(ctx, item.AccountID)
			if err != nil {
				return err
			}
			res := xianyu.UnshelveItem(ctx, cookie, item.ItemID, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, item.AccountID),
			})
			if !res.Success {
				return fmt.Errorf("%s", res.Message)
			}
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifySvc.Send(ctx, event, title, markdown, false)
			return nil
		},
	}

	// Seed default compliance rules, repair rounded 19-digit order numbers, and deduplicate chat messages at server startup.
	if store != nil {
		_ = compliance.EnsureDefaultRules(context.Background(), store)
		xianyu.RepairRoundedOrderNumbers(context.Background(), store)
		xianyu.DeduplicateAllChatMessages(context.Background(), store)

		// Startup check: 8 seconds after boot, backfill full history once for any enabled
		// non-channel account whose local order count is lower than its sold platform_items count.
		go func(srv *Server) {
			time.Sleep(8 * time.Second)
			if srv.Store == nil || srv.Store.DB == nil {
				return
			}
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			rows, err := srv.Store.DB.QueryContext(bgCtx, `
				SELECT a.id
				FROM accounts a
				WHERE a.enabled = 1
				  AND a.seller_type != 'channel'
				  AND TRIM(a.cookie) != ''
				  AND (SELECT COUNT(*) FROM orders o WHERE o.account_id = a.id) <
				      (SELECT COUNT(*) FROM platform_items pi WHERE pi.account_id = a.id AND LOWER(pi.status) = 'sold')
			`)
			if err != nil {
				return
			}
			var accIDs []int64
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					accIDs = append(accIDs, id)
				}
			}
			_ = rows.Close()
			for _, accID := range accIDs {
				_, _, _, _ = xianyu.SyncAccountSellerOrders(bgCtx, srv.Store, srv.ConnMgr, srv.RiskGuard, accID, true, nil)
			}
		}(s)
	}

	return s
}

// Router builds the root chi.Router with all public, admin, webhook, MCP, media, and SPA routes.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(middleware.RealIP)
	r.Use(middleware.Compress(5))

	// Static uploads & listing images
	uploadsDir := s.Cfg.UploadsDir
	if strings.TrimSpace(uploadsDir) == "" {
		uploadsDir = filepath.Join(s.Cfg.DataDir, "uploads")
	}
	_ = os.MkdirAll(uploadsDir, 0o755)
	r.Handle("/uploads/*", http.StripPrefix("/uploads/", http.FileServer(http.Dir(uploadsDir))))
	listingImgDir := filepath.Join(s.Cfg.DataDir, "listing_images")
	_ = os.MkdirAll(listingImgDir, 0o755)
	r.Handle("/listing_images/*", http.StripPrefix("/listing_images/", http.FileServer(http.Dir(listingImgDir))))

	// Streamable HTTP MCP endpoint
	if s.MCPHandler != nil {
		r.Handle("/mcp", s.MCPHandler)
		r.Handle("/mcp/*", s.MCPHandler)
	}

	// API routes
	r.Route("/api", func(api chi.Router) {
		api.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req)
				switch req.Method {
				case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
					s.invalidateReadCache()
				}
			})
		})
		// Public endpoints
		api.Get("/health", s.handleHealth)
		api.Post("/auth/login", s.handleLogin)
		api.Post("/public/redeem", s.handlePublicRedeem)
		api.Post("/webhooks/sellauth", s.handleSellAuthWebhook)
		api.Get("/webhooks/digiseller", s.handleDigisellerWebhook)
		api.Post("/webhooks/digiseller", s.handleDigisellerWebhook)
		api.Post("/webhooks/inbound/{code}", s.handleInboundWebhook)

		// Admin-protected endpoints
		api.Group(func(priv chi.Router) {
			priv.Use(security.RequireAdmin(s.Store, s.Cfg))

			// Auth
			priv.Get("/auth/me", s.handleAuthMe)
			priv.Post("/auth/logout", s.handleLogout)
			priv.Post("/auth/password", s.handleChangePassword)

			// Dashboard & Sync
			priv.Get("/dashboard", s.handleDashboard)
			priv.Post("/sync/touch", s.handleSyncTouch)
			priv.Get("/sync/status", s.handleSyncStatusAll)

			// Accounts & QR Login
			priv.Get("/accounts", s.handleListAccounts)
			priv.Post("/accounts", s.handleCreateAccount)
			priv.Post("/accounts/qr/start", s.handleQRStart)
			priv.Get("/accounts/qr/{session_id}/poll", s.handleQRPoll)
			priv.Patch("/accounts/{id}", s.handlePatchAccount)
			priv.Delete("/accounts/{id}", s.handleDeleteAccount)
			priv.Put("/accounts/{id}/cookie", s.handleReplaceCookie)
			priv.Post("/accounts/{id}/verify", s.handleVerifyAccount)
			priv.Post("/accounts/{id}/items/sync", s.handleSyncAccountItems)
			priv.Post("/accounts/{id}/sync", s.handleStartAccountHistorySync)
			priv.Get("/accounts/{id}/sync/status", s.handleAccountHistorySyncStatus)

			// Items
			priv.Get("/items/summary", s.handleItemsSummary)
			priv.Get("/items", s.handleListItems)
			priv.Patch("/items/{item_id}", s.handleEditItem)
			priv.Delete("/items/{item_id}", s.handleDeleteItem)
			priv.Post("/items/{item_id}/shelve", s.handleShelveItem)
			priv.Post("/items/{item_id}/unshelve", s.handleUnshelveItem)
			priv.Post("/items/{item_id}/polish", s.handlePolishItem)
			priv.Post("/items/{item_id}/bind", s.handleBindItem)

			// Products & Multi-Spec Mappings
			priv.Get("/products", s.handleListProducts)
			priv.Post("/products", s.handleCreateProduct)
			priv.Patch("/products/{id}", s.handlePatchProduct)
			priv.Put("/products/{id}", s.handlePatchProduct)
			priv.Delete("/products/{id}", s.handleDeleteProduct)
			priv.Post("/products/{id}/test-webhook", s.handleTestProductWebhook)
			priv.Post("/products/{id}/test-delivery", s.handleTestProductDelivery)
			priv.Post("/products/{id}/listings", s.handleCreateProductListing)
			priv.Get("/products/{id}/stock", s.handleListStock)
			priv.Post("/products/{id}/stock", s.handleBatchImportStock)
			priv.Delete("/products/{id}/stock", s.handlePurgeStock)
			priv.Post("/products/{id}/stock/dedup", s.handleDedupStock)
			priv.Get("/products/{id}/stock/export", s.handleExportStock)
			priv.Post("/products/{id}/stock/purge", s.handlePurgeStock)

			priv.Get("/spec-mappings", s.handleListSpecMappings)
			priv.Post("/spec-mappings", s.handleCreateSpecMapping)
			priv.Put("/spec-mappings/{id}", s.handleUpdateSpecMapping)
			priv.Patch("/spec-mappings/{id}", s.handleUpdateSpecMapping)
			priv.Delete("/spec-mappings/{id}", s.handleDeleteSpecMapping)

			// Listings
			priv.Get("/listings", s.handleListListings)
			priv.Post("/listings", s.handleCreateListing)
			priv.Patch("/listings/{id}", s.handlePatchListing)
			priv.Delete("/listings/{id}", s.handleDeleteListing)
			priv.Post("/listings/{id}/approve", s.handleApproveListing)
			priv.Post("/listings/{id}/publish", s.handlePublishListing)

			// Suppliers
			priv.Get("/supplier-adapters", s.handleListSupplierAdapters)
			priv.Get("/suppliers", s.handleListSuppliers)
			priv.Post("/suppliers", s.handleCreateSupplier)
			priv.Get("/suppliers/{id}", s.handleGetSupplier)
			priv.Patch("/suppliers/{id}", s.handlePatchSupplier)
			priv.Delete("/suppliers/{id}", s.handleDeleteSupplier)
			priv.Post("/suppliers/{id}/test", s.handleTestSupplier)
			priv.Get("/suppliers/{id}/catalog", s.handleSupplierCatalog)
			priv.Get("/suppliers/{id}/products/*", s.handleSupplierProduct)
			priv.Get("/suppliers/{id}/orders", s.handleSupplierOrders)
			priv.Post("/suppliers/{id}/reconcile", s.handleReconcileSupplierOrders)

			// Inventory
			priv.Get("/inventory", s.handleListStock)
			priv.Post("/inventory", s.handleBatchImportStock)
			priv.Post("/inventory/dedup", s.handleDedupStock)
			priv.Get("/inventory/export", s.handleExportStock)
			priv.Post("/inventory/purge", s.handlePurgeStock)
			priv.Delete("/inventory/{id}", s.handleDeleteInventoryItem)

			// Orders
			priv.Get("/orders/summary", s.handleOrdersSummary)
			priv.Get("/orders", s.handleListOrders)
			priv.Post("/orders/sync", s.handleSyncOrders)
			priv.Post("/orders/sync-cost", s.handleSyncOrdersCost)
			priv.Post("/orders/history-sync", s.handleOrdersHistorySync)
			priv.Get("/orders/history-sync/status", s.handleOrdersHistorySyncStatus)
			priv.Get("/orders/{id}", s.handleGetOrder)
			priv.Patch("/orders/{id}/cost", s.handleUpdateOrderCost)
			priv.Post("/orders/{id}/fulfill", s.handleFulfillOrder)
			priv.Post("/orders/{id}/ship", s.handleShipOrder)
			priv.Post("/orders/{id}/rate", s.handleRateOrder)
			priv.Get("/orders/{id}/evidence-pack", s.handleOrderEvidencePack)

			// Messages, Auto-reply Rules & AI Smart CS
			priv.Get("/messages", s.handleListMessages)
			priv.Post("/messages/send", s.handleSendMessage)
			priv.Get("/rules", s.handleListRules)
			priv.Post("/rules", s.handleCreateRule)
			priv.Patch("/rules/{id}", s.handlePatchRule)
			priv.Delete("/rules/{id}", s.handleDeleteRule)
			priv.Get("/ai-cs/config", s.handleGetAICSConfig)
			priv.Put("/ai-cs/config", s.handlePutAICSConfig)
			priv.Patch("/ai-cs/config", s.handlePutAICSConfig)
			priv.Post("/ai-cs/test", s.handleTestAICS)

			// Chat Conversations (both /api/chat/* and /api/conversations/* aliases)
			priv.Get("/chat/conversations", s.handleListConversations)
			priv.Post("/chat/conversations/open", s.handleOpenConversation)
			priv.Get("/chat/summary", s.handleChatSummary)
			priv.Get("/chat/conversations/{id}", s.handleGetConversation)
			priv.Get("/chat/conversations/{id}/messages", s.handleListConversationMessages)
			priv.Post("/chat/conversations/{id}/read", s.handleMarkConversationRead)
			priv.Post("/chat/read-all", s.handleMarkAllConversationsRead)
			priv.Post("/chat/conversations/{id}/reply", s.handleReplyConversation)
			priv.Post("/chat/conversations/{id}/ai-pause", s.handlePauseConversationAI)
			priv.Post("/chat/sync", s.handleStartChatSync)
			priv.Get("/chat/sync/status", s.handleChatSyncStatus)
			priv.Post("/chat/sync/cancel", s.handleCancelChatSync)
			priv.Get("/chat/media", s.handleChatMediaProxy)
			priv.Post("/chat/messages/{id}/transcribe", s.handleTranscribeChatMessage)

			priv.Get("/conversations", s.handleListConversations)
			priv.Post("/conversations/open", s.handleOpenConversation)
			priv.Get("/conversations/{id}", s.handleGetConversation)
			priv.Get("/conversations/{id}/messages", s.handleListConversationMessages)
			priv.Post("/conversations/{id}/read", s.handleMarkConversationRead)
			priv.Post("/conversations/{id}/reply", s.handleReplyConversation)
			priv.Post("/conversations/{id}/ai-pause", s.handlePauseConversationAI)

			// Media, Xianyu Helpers, AI & Market Search
			priv.Post("/media/upload", s.handleMediaUpload)
			priv.Get("/xianyu/categories", s.handleXianyuCategories)
			priv.Get("/xianyu/addresses", s.handleXianyuAddresses)
			priv.Post("/ai/generate", s.handleAIGenerate)
			priv.Post("/market/search", s.handleMarketSearch)

			// Settings & Audit Logs
			priv.Get("/settings", s.handleGetSettings)
			priv.Patch("/settings", s.handlePatchSettings)
			priv.Post("/settings/test-notify", s.handleTestNotify)
			priv.Get("/audit-logs", s.handleAuditLogs)

			// v2 Multi-Channel Hub, Analytics, Compliance & Watchdog
			priv.Get("/analytics/profit", s.handleProfitAnalytics)
			priv.Post("/compliance/scan", s.handleComplianceScan)
			priv.Get("/compliance/rules", s.handleListComplianceRules)
			priv.Post("/compliance/rules", s.handleUpsertComplianceRule)
			priv.Patch("/compliance/rules/{id}", s.handlePatchComplianceRule)
			priv.Delete("/compliance/rules/{id}", s.handleDeleteComplianceRule)
			priv.Post("/compliance/probe-keyword", s.handleComplianceProbeKeyword)
			priv.Get("/compliance/audit-insights", s.handleComplianceAuditInsights)
			priv.Post("/watchdog/run", s.handleWatchdogRun)
			priv.Get("/watchdog/status", s.handleWatchdogStatus)
			priv.Get("/channels", s.handleListChannels)
			priv.Post("/channels", s.handleCreateChannel)
			priv.Patch("/channels/{id}", s.handlePatchChannel)
			priv.Delete("/channels/{id}", s.handleDeleteChannel)
			priv.Get("/redeem-codes", s.handleListRedeemCodes)
			priv.Post("/redeem-codes", s.handleCreateRedeemCodes)
			priv.Delete("/redeem-codes/{id}", s.handleDeleteRedeemCode)
		})
	})

	// SPA Fallback for embedded web/dist
	if s.WebFS != nil {
		r.NotFound(s.handleSPA)
	}

	return r
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/mcp") {
		writeError(w, http.StatusNotFound, "Not Found")
		return
	}
	cleanPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if cleanPath == "" || cleanPath == "." {
		cleanPath = "index.html"
	}

	if f, err := s.WebFS.Open(cleanPath); err == nil {
		defer f.Close()
		if stat, statErr := f.Stat(); statErr == nil && !stat.IsDir() {
			if rs, ok := f.(io.ReadSeeker); ok {
				http.ServeContent(w, r, stat.Name(), stat.ModTime(), rs)
				return
			}
			data, _ := io.ReadAll(f)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}

	// SPA fallback to index.html
	idx, err := s.WebFS.Open("index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer idx.Close()
	data, err := io.ReadAll(idx)
	if err != nil {
		http.Error(w, "failed to load index.html", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// --------------------------------------------------------------------------- Shared HTTP helpers

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(dst)
}

func parsePathInt64(r *http.Request, key string) (int64, error) {
	raw := strings.TrimSpace(chi.URLParam(r, key))
	return strconv.ParseInt(raw, 10, 64)
}

func parseQueryInt(r *http.Request, key string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func parseQueryInt64Ptr(r *http.Request, key string) *int64 {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func parseQueryBoolPtr(r *http.Request, key string) *bool {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	if raw == "" {
		return nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		b := true
		return &b
	case "0", "false", "no", "off":
		b := false
		return &b
	default:
		return nil
	}
}

func actorFromRequest(r *http.Request) string {
	if p, ok := security.PrincipalFromContext(r.Context()); ok && p.Username != "" {
		return p.Username
	}
	return "admin"
}

func (s *Server) getAccountCookie(ctx context.Context, accountID int64) (string, error) {
	var cookie string
	err := s.Store.Reader().QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE id = ?`, accountID).Scan(&cookie)
	if err != nil {
		return "", fmt.Errorf("账号不存在")
	}
	if strings.TrimSpace(cookie) == "" {
		return "", fmt.Errorf("账号未配置 Cookie")
	}
	return cookie, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStrPtr(raw string) *string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v := raw
	return &v
}
