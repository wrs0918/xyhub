package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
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
	BrowserKeeper *xianyu.BrowserKeeper
	Watchdog      *watchdog.Watchdog
	DigisellerCli *channels.DigisellerClient
	WebFS              fs.FS
	MCPHandler         http.Handler
	SupplierOpts       []suppliers.BuildOption
	ImageOCRHTTPClient *http.Client
	ChannelSyncOpts    []channels.OutboundSyncOptions

	touchMu     sync.Mutex
	lastTouchAt map[int64]time.Time
	touchSem    chan struct{}

	readCache *jsonTTLCache

	watchdogMu     sync.RWMutex
	watchdogState  WatchdogStatusResp
	watchdogActive bool

	chatSyncMu       sync.Mutex
	chatSyncCancel   map[int64]context.CancelFunc
	lazyChatMu       sync.Mutex
	lastLazyChatSync map[string]time.Time

	replyDebounceMu sync.Mutex
	replyDebounce   map[string]*pendingDebouncedReply

	sseHub *SSEHub

	loginLimiter       *slidingWindowLimiter
	cookieCloudLimiter *slidingWindowLimiter
	trustedProxies     []netip.Prefix
}

// Options configures optional dependencies when constructing a Server.
type Options struct {
	WebFS         fs.FS
	MCPHandler    http.Handler
	ConnMgr       *xianyu.ConnectionManager
	BrowserKeeper *xianyu.BrowserKeeper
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
		riskGuard = xianyu.NewRiskGuardWithStore(time.Duration(cfg.MutationMinIntervalSec*float64(time.Second)), store, func(ctx context.Context, event, title, markdown string) {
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
		BrowserKeeper:  opts.BrowserKeeper,
		DigisellerCli:  opts.DigisellerCli,
		WebFS:          opts.WebFS,
		MCPHandler:     opts.MCPHandler,
		SupplierOpts:   opts.SupplierOpts,
		lastTouchAt:    make(map[int64]time.Time),
		touchSem:       make(chan struct{}, 8),
		readCache:      newJSONTTLCache(),
		chatSyncCancel:   make(map[int64]context.CancelFunc),
		lastLazyChatSync: make(map[string]time.Time),
		sseHub:             NewSSEHub(),
		loginLimiter:       newSlidingWindowLimiter(15, time.Minute),
		cookieCloudLimiter: newSlidingWindowLimiter(30, time.Minute),
		trustedProxies:     cfg.TrustedProxyPrefixes(),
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
		ShelveFn: func(ctx context.Context, item *db.PlatformItem) error {
			cookie, err := s.getAccountCookie(ctx, item.AccountID)
			if err != nil {
				return err
			}
			res := xianyu.ShelveItem(ctx, cookie, item.ItemID, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, item.AccountID),
			})
			if !res.Success {
				return fmt.Errorf("%s", res.Message)
			}
			return nil
		},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			cookie, err := s.getAccountCookie(ctx, item.AccountID)
			if err != nil {
				return err
			}
			price := newPriceCNY
			res := xianyu.EditOnlineItem(ctx, cookie, item.ItemID, &xianyu.ItemEditParams{
				PriceCNY: &price,
			}, &xianyu.MTOPOptions{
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
		NotifyInternalFn: func(ctx context.Context, event, title, markdown string) error {
			notifySvc.SendInternalOnly(ctx, event, title, markdown)
			return nil
		},
		OnReport: func(report *watchdog.RunReport, duration time.Duration, err error) {
			s.recordWatchdogReport(report, duration, err)
			if err == nil && report != nil && !report.ProbeOnly && store != nil {
				productIDs := make([]int64, 0, len(report.Results))
				for _, res := range report.Results {
					if res.ProductID > 0 {
						productIDs = append(productIDs, res.ProductID)
					}
				}
				if len(productIDs) > 0 {
					channels.TriggerAsyncProductSync(store, notifySvc, productIDs, "watchdog", s.ChannelSyncOpts...)
				}
			}
		},
	}

	fulfillment.SetGlobalStockChangeHook(func(_ context.Context, hookStore *db.Store, notifier *notify.Service, productID int64) {
		if productID <= 0 {
			return
		}
		var syncOpts []channels.OutboundSyncOptions
		if hookStore == s.Store {
			syncOpts = s.ChannelSyncOpts
		}
		channels.TriggerAsyncProductSync(hookStore, notifier, []int64{productID}, "inventory", syncOpts...)
	})

	// Seed default compliance rules, repair rounded 19-digit order numbers, and deduplicate chat messages at server startup.
	if store != nil {
		if err := compliance.EnsureDefaultRules(context.Background(), store); err != nil {
			slog.Warn("ensure default compliance rules failed", "err", err)
		}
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
			var accIDs []int64
			func() {
				rows, err := srv.Store.Reader().QueryContext(bgCtx, `
					SELECT a.id
					FROM accounts a
					WHERE a.enabled = 1
					  AND a.seller_type != 'channel'
					  AND TRIM(a.cookie) != ''
					  AND (SELECT COUNT(*) FROM orders o WHERE o.account_id = a.id) <
					      (SELECT COUNT(*) FROM platform_items pi WHERE pi.account_id = a.id AND LOWER(pi.status) = 'sold')
				`)
				if err != nil {
					if !strings.Contains(strings.ToLower(err.Error()), "database is closed") {
						slog.Warn("query accounts for startup history backfill failed", "err", err)
					}
					return
				}
				defer rows.Close()
				for rows.Next() {
					var id int64
					if rows.Scan(&id) == nil {
						accIDs = append(accIDs, id)
					}
				}
				if rErr := rows.Err(); rErr != nil && !strings.Contains(strings.ToLower(rErr.Error()), "database is closed") {
					slog.Warn("iterate accounts for startup history backfill failed", "err", rErr)
				}
			}()
			for _, accID := range accIDs {
				if _, _, _, syncErr := xianyu.SyncAccountSellerOrders(bgCtx, srv.Store, srv.ConnMgr, srv.RiskGuard, accID, true, nil); syncErr != nil {
					slog.Warn("startup backfill seller orders failed", "account_id", accID, "err", syncErr)
				}
			}
		}(s)
	}

	return s
}

// Router builds the root chi.Router with all public, admin, webhook, MCP, media, and SPA routes.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)

	// Static uploads & listing images (directory listing disabled, nosniff enforced)
	uploadsDir := s.Cfg.UploadsDir
	if strings.TrimSpace(uploadsDir) == "" {
		uploadsDir = filepath.Join(s.Cfg.DataDir, "uploads")
	}
	_ = os.MkdirAll(uploadsDir, 0o755)
	r.Handle("/uploads/*", noSniffStaticHandler("/uploads/", uploadsDir))
	listingImgDir := filepath.Join(s.Cfg.DataDir, "listing_images")
	_ = os.MkdirAll(listingImgDir, 0o755)
	r.Handle("/listing_images/*", noSniffStaticHandler("/listing_images/", listingImgDir))

	// Streamable HTTP MCP endpoint
	if s.MCPHandler != nil {
		r.Handle("/mcp", s.MCPHandler)
		r.Handle("/mcp/*", s.MCPHandler)
	}

	// API routes
	r.Route("/api", func(api chi.Router) {
		// Zero-buffering SSE endpoint MUST stay outside middleware.Compress(5)
		api.With(security.RequireAdmin(s.Store, s.Cfg)).Get("/events", s.handleEventsSSE)

		// Compressed REST endpoints
		api.Group(func(c chi.Router) {
			c.Use(s.structuredAPILogMiddleware)
			c.Use(maxBodyBytesMiddleware(2<<20, 65<<20))
			c.Use(middleware.Compress(5))
			c.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					next.ServeHTTP(w, req)
					switch req.Method {
					case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
						s.invalidateReadCache()
					}
				})
			})
			// Public endpoints
			c.Get("/health", s.handleHealthStatus)
			c.Post("/auth/login", s.handleLogin)
			c.Post("/public/redeem", s.handlePublicRedeem)
			c.Get("/public/relogin/{token}", s.handlePublicReloginStatus)
			c.Post("/public/relogin/{token}/qr/start", s.handlePublicReloginQRStart)
			c.Post("/public/relogin/{token}/qr/poll", s.handlePublicReloginQRPoll)
			c.Post("/public/cookiecloud/update", s.handlePublicCookieCloudUpdate)
			c.Get("/public/cookiecloud/get/{uuid}", s.handlePublicCookieCloudGet)
			c.Post("/webhooks/sellauth", s.handleSellAuthWebhook)
			c.Get("/webhooks/digiseller", s.handleDigisellerWebhook)
			c.Post("/webhooks/digiseller", s.handleDigisellerWebhook)
			c.Post("/webhooks/inbound/{code}", s.handleInboundWebhook)

			// Admin-protected endpoints
			c.Group(func(priv chi.Router) {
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
			priv.Post("/accounts/{id}/keepalive", s.handleKeepAliveAccount)
			priv.Post("/accounts/{id}/relogin-link", s.handleCreateReloginLink)
			priv.Post("/accounts/{id}/test-proxy", s.handleTestAccountProxy)
			priv.Post("/accounts/{id}/items/sync", s.handleSyncAccountItems)
			priv.Post("/accounts/{id}/sync", s.handleStartAccountHistorySync)
			priv.Get("/accounts/{id}/sync/status", s.handleAccountHistorySyncStatus)

			// Persistent Chromium Browser Keeper
			priv.Get("/browser-keeper/status", s.handleBrowserKeeperStatus)
			priv.Post("/accounts/{id}/browser/refresh", s.handleBrowserRefresh)
			priv.Post("/accounts/{id}/browser/session/start", s.handleBrowserSessionStart)
			priv.Get("/accounts/{id}/browser/session/screenshot", s.handleBrowserSessionScreenshot)
			priv.Post("/accounts/{id}/browser/session/action", s.handleBrowserSessionAction)
			priv.Post("/accounts/{id}/browser/session/stop", s.handleBrowserSessionStop)

			// Items & Exposure Growth Engine
			priv.Get("/items/summary", s.handleItemsSummary)
			priv.Get("/items", s.handleListItems)
			priv.Patch("/items/{item_id}", s.handleEditItem)
			priv.Delete("/items/{item_id}", s.handleDeleteItem)
			priv.Post("/items/{item_id}/shelve", s.handleShelveItem)
			priv.Post("/items/{item_id}/unshelve", s.handleUnshelveItem)
			priv.Post("/items/{item_id}/polish", s.handlePolishItem)
			priv.Post("/items/{item_id}/probe-removed", s.handleProbeRemovedItem)
			priv.Post("/items/{item_id}/bind", s.handleBindItem)
			priv.Get("/exposure/insights", s.handleExposureInsights)
			priv.Post("/exposure/polish-batch", s.handleExposurePolishBatch)
			priv.Post("/exposure/relist-preview", s.handleExposureRelistPreview)
			priv.Post("/exposure/relist-execute", s.handleExposureRelistExecute)

			// Products & Multi-Spec Mappings
			priv.Get("/products", s.handleListProducts)
			priv.Post("/products", s.handleCreateProduct)
			priv.Patch("/products/{id}", s.handlePatchProduct)
			priv.Put("/products/{id}", s.handlePatchProduct)
			priv.Delete("/products/{id}", s.handleDeleteProduct)
			priv.Post("/products/{id}/test-webhook", s.handleTestProductWebhook)
			priv.Post("/products/{id}/test-delivery", s.handleTestProductDelivery)
			priv.Get("/products/{id}/bindings", s.handleListProductBindings)
			priv.Post("/products/{id}/bindings", s.handleCreateProductBinding)
			priv.Patch("/products/{id}/bindings/{binding_id}", s.handlePatchProductBinding)
			priv.Delete("/products/{id}/bindings/{binding_id}", s.handleDeleteProductBinding)
			priv.Post("/products/{id}/bindings/{binding_id}/verify", s.handleVerifyProductBinding)
			priv.Post("/products/{id}/listings", s.handleCreateProductListing)
			priv.Post("/products/{id}/sync-price", s.handleSyncProductPrice)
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
			priv.Post("/listings/bulk-import", s.handleBulkImportListings)
			priv.Patch("/listings/{id}", s.handlePatchListing)
			priv.Delete("/listings/{id}", s.handleDeleteListing)
			priv.Post("/listings/{id}/approve", s.handleApproveListing)
			priv.Post("/listings/{id}/publish", s.handlePublishListing)

			// Suppliers
			priv.Get("/supplier-adapters", s.handleListSupplierAdapters)
			priv.Get("/suppliers", s.handleListSuppliers)
			priv.Post("/suppliers", s.handleCreateSupplier)
			priv.Get("/suppliers/catalog", s.handleAllSuppliersCatalog)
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
			priv.Post("/orders/{id}/refresh", s.handleRefreshOrder)
			priv.Get("/orders/{id}/logs", s.handleGetOrderLogs)
			priv.Post("/orders/{id}/release-stock", s.handleReleaseOrderStock)
			priv.Patch("/orders/{id}/cost", s.handleUpdateOrderCost)
			priv.Post("/orders/{id}/fulfill", s.handleFulfillOrder)
			priv.Post("/orders/{id}/ship", s.handleShipOrder)
			priv.Post("/orders/{id}/rate", s.handleRateOrder)
			priv.Post("/orders/{id}/nudge", s.handleNudgeOrder)
			priv.Post("/orders/{id}/adjust-price", s.handleAdjustOrderPrice)
			priv.Post("/orders/{id}/flower", s.handleOrderRequireFlower)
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
			priv.Get("/ext-agent/config", s.handleGetExtAgentConfig)
			priv.Put("/ext-agent/config", s.handlePutExtAgentConfig)
			priv.Post("/settings/test-ext-agent", s.handleTestExtAgent)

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
			priv.Patch("/chat/conversations/{id}/note", s.handleUpdateConversationNote)
			priv.Get("/chat/quick-replies", s.handleGetQuickReplies)
			priv.Put("/chat/quick-replies", s.handlePutQuickReplies)
			priv.Post("/chat/sync", s.handleStartChatSync)
			priv.Get("/chat/sync/status", s.handleChatSyncStatus)
			priv.Post("/chat/sync/cancel", s.handleCancelChatSync)
			priv.Get("/chat/media", s.handleChatMediaProxy)
			priv.Post("/chat/messages/{id}/transcribe", s.handleTranscribeChatMessage)
			priv.Post("/chat/messages/{id}/recall", s.handleRecallChatMessage)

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
			priv.Post("/ai/test", s.handleTestAIConnection)
			priv.Post("/ai/models", s.handleListAIModels)
			priv.Post("/market/search", s.handleMarketSearch)
			priv.Post("/market/price-suggest", s.handleMarketPriceSuggest)

			// Settings, Notifications & Audit Logs
			priv.Get("/settings", s.handleGetSettings)
			priv.Patch("/settings", s.handlePatchSettings)
			priv.Put("/settings", s.handlePatchSettings)
			priv.Post("/settings/test-notify", s.handleTestNotify)
			priv.Get("/autopilot/opportunities", s.handleAutopilotOpportunities)
			priv.Post("/autopilot/scan", s.handleAutopilotScan)
			priv.Get("/automation/runs", s.handleListAutomationRuns)
			priv.Get("/notifications/channels", s.handleListNotificationChannels)
			priv.Put("/notifications/channels/{id}", s.handleUpdateNotificationChannel)
			priv.Post("/notifications/channels/{id}/test", s.handleTestNotificationChannel)
			priv.Get("/notifications/logs", s.handleNotificationLogs)
			priv.Get("/audit-logs", s.handleAuditLogs)

			// v2 Multi-Channel Hub, Analytics, Compliance & Watchdog
			priv.Get("/analytics/profit", s.handleProfitAnalytics)
			priv.Post("/compliance/scan", s.handleComplianceScan)
			priv.Post("/compliance/scan-image", s.handleComplianceScanImage)
			priv.Post("/compliance/scan-images", s.handleComplianceScanImages)
			priv.Get("/compliance/rules", s.handleListComplianceRules)
			priv.Post("/compliance/rules", s.handleUpsertComplianceRule)
			priv.Patch("/compliance/rules/{id}", s.handlePatchComplianceRule)
			priv.Delete("/compliance/rules/{id}", s.handleDeleteComplianceRule)
			priv.Post("/compliance/probe-keyword", s.handleComplianceProbeKeyword)
			priv.Get("/compliance/audit-insights", s.handleComplianceAuditInsights)
			priv.Post("/watchdog/run", s.handleWatchdogRun)
			priv.Get("/watchdog/status", s.handleWatchdogStatus)
			priv.Post("/watchdog/apply-strategy", s.handleWatchdogApplyStrategy)
			priv.Post("/cookiecloud/generate-credentials", s.handleCookieCloudGenerateCredentials)
			priv.Post("/cookiecloud/pull", s.handleCookieCloudPull)
			priv.Get("/channels", s.handleListChannels)
			priv.Post("/channels", s.handleCreateChannel)
			priv.Patch("/channels/{id}", s.handlePatchChannel)
			priv.Delete("/channels/{id}", s.handleDeleteChannel)
			priv.Post("/channels/{id}/sync", s.handleSyncChannel)
			priv.Get("/channels/{id}/sync-logs", s.handleListChannelSyncLogs)
			priv.Get("/redeem-codes", s.handleListRedeemCodes)
			priv.Post("/redeem-codes", s.handleCreateRedeemCodes)
			priv.Delete("/redeem-codes/{id}", s.handleDeleteRedeemCode)
			})
		})
	})

	// SPA Fallback for embedded web/dist
	if s.WebFS != nil {
		r.NotFound(s.handleSPA)
	}

	return r
}

func (s *Server) handleHealthStatus(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readCache.GetOrCompute("health", 1*time.Second, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

		var totalAccounts, onlineAccounts, expiredAccounts int
		rows, qErr := s.Store.Reader().QueryContext(ctx, `
			SELECT id, ws_connected, COALESCE(cookie_status, 'unknown')
			FROM accounts
			WHERE seller_type != 'channel'
		`)
		if qErr == nil {
			for rows.Next() {
				var (
					id           int64
					wsConn       bool
					cookieStatus string
				)
				if rows.Scan(&id, &wsConn, &cookieStatus) != nil {
					continue
				}
				totalAccounts++
				if cookieStatus != "valid" {
					expiredAccounts++
					continue
				}
				connected := wsConn
				if s.ConnMgr != nil {
					connected = s.ConnMgr.IsConnected(id)
				}
				if connected {
					onlineAccounts++
				}
			}
			_ = rows.Close()
		}

		return map[string]any{
			"status":           "ok",
			"automation":       autoEnabled,
			"online_accounts":  onlineAccounts,
			"expired_accounts": expiredAccounts,
			"total_accounts":   totalAccounts,
		}, nil
	})
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeRawJSON(w, http.StatusOK, raw)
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

type noListingFS struct {
	fs http.FileSystem
}

func (n noListingFS) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}

func noSniffStaticHandler(prefix, dir string) http.Handler {
	fileSrv := http.StripPrefix(prefix, http.FileServer(noListingFS{fs: http.Dir(dir)}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fileSrv.ServeHTTP(w, r)
	})
}

func writeInternalError(w http.ResponseWriter, r *http.Request, op string, err error) {
	pathStr := ""
	method := ""
	if r != nil {
		method = r.Method
		if r.URL != nil {
			pathStr = redactPathForLog(r.URL.Path)
		}
	}
	slog.Error("internal api error", "op", op, "method", method, "path", pathStr, "err", err)
	writeError(w, http.StatusInternalServerError, "服务器内部错误，请稍后重试")
}

func extractPeerIP(remoteAddr string) (netip.Addr, string) {
	raw := strings.TrimSpace(remoteAddr)
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = raw
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		unmapped := addr.Unmap()
		return unmapped, unmapped.String()
	}
	return netip.Addr{}, host
}

func (s *Server) isTrustedProxyIP(addr netip.Addr) bool {
	if !addr.IsValid() || len(s.trustedProxies) == 0 {
		return false
	}
	unmapped := addr.Unmap()
	for _, p := range s.trustedProxies {
		if p.Contains(unmapped) {
			return true
		}
	}
	return false
}

func (s *Server) isTrustedProxy(remoteAddr string) bool {
	addr, _ := extractPeerIP(remoteAddr)
	return s.isTrustedProxyIP(addr)
}

func (s *Server) clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	peerAddr, peerStr := extractPeerIP(r.RemoteAddr)
	if !s.isTrustedProxyIP(peerAddr) {
		return peerStr
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		// Walk right-to-left skipping trusted proxies to prevent client-spoofed left entries.
		var firstValid string
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if cand == "" {
				continue
			}
			addr, err := netip.ParseAddr(strings.Trim(cand, "[]"))
			if err != nil {
				continue
			}
			unmapped := addr.Unmap()
			firstValid = unmapped.String()
			if !s.isTrustedProxyIP(unmapped) {
				return unmapped.String()
			}
		}
		if firstValid != "" {
			return firstValid
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(strings.Trim(xri, "[]")); err == nil {
			return addr.Unmap().String()
		}
	}
	return peerStr
}

func (s *Server) isHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !s.isTrustedProxy(r.RemoteAddr) {
		return false
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.IndexByte(proto, ','); idx > 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func maxBodyBytesMiddleware(defaultLimit, uploadLimit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limit := defaultLimit
			if r.URL != nil && r.URL.Path == "/api/media/upload" {
				limit = uploadLimit
			} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/form-data") {
				limit = uploadLimit
			}
			if r.ContentLength > limit {
				writeError(w, http.StatusRequestEntityTooLarge, "请求体过大")
				return
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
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
	cookie, err = s.Store.OpenCookie(cookie)
	if err != nil {
		return "", fmt.Errorf("解密账号 Cookie 失败: %w", err)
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

func isSensitiveQueryKey(rawKey string) bool {
	k := strings.ToLower(strings.TrimSpace(rawKey))
	if unescaped, err := url.QueryUnescape(k); err == nil {
		k = strings.ToLower(strings.TrimSpace(unescaped))
	}
	switch k {
	case "token", "access_token", "auth_token", "api_key", "apikey", "secret",
		"client_secret", "webhook_secret", "cookie", "cookies", "password",
		"passwd", "pwd", "uniquecode", "unique_code", "sign", "signature", "code":
		return true
	}
	return strings.Contains(k, "token") ||
		strings.Contains(k, "secret") ||
		strings.Contains(k, "password") ||
		strings.Contains(k, "passwd") ||
		strings.Contains(k, "apikey") ||
		strings.Contains(k, "api_key") ||
		strings.Contains(k, "cookie") ||
		strings.Contains(k, "uniquecode") ||
		strings.Contains(k, "unique_code") ||
		strings.Contains(k, "signature")
}

func redactQueryForLog(rawQuery string) string {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "&")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		k, _, hasEq := strings.Cut(part, "=")
		if isSensitiveQueryKey(k) {
			if hasEq {
				out = append(out, k+"=***")
			} else {
				out = append(out, "***")
			}
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, "&")
}

func redactPathForLog(rawPath string) string {
	if rawPath == "" {
		return "/"
	}
	switch {
	case strings.HasPrefix(rawPath, "/api/public/relogin/"):
		segs := strings.Split(rawPath, "/")
		if len(segs) > 4 && segs[4] != "" {
			segs[4] = "***"
		}
		return strings.Join(segs, "/")
	case strings.HasPrefix(rawPath, "/api/public/cookiecloud/get/"):
		segs := strings.Split(rawPath, "/")
		if len(segs) > 5 && segs[5] != "" {
			segs[5] = "***"
		}
		return strings.Join(segs, "/")
	case strings.HasPrefix(rawPath, "/api/webhooks/inbound/"):
		segs := strings.Split(rawPath, "/")
		if len(segs) > 4 && segs[4] != "" {
			segs[4] = "***"
		}
		return strings.Join(segs, "/")
	default:
		return rawPath
	}
}

func (s *Server) structuredAPILogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, req.ProtoMajor)
		next.ServeHTTP(ww, req)

		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}
		isMutating := req.Method == http.MethodPost ||
			req.Method == http.MethodPut ||
			req.Method == http.MethodPatch ||
			req.Method == http.MethodDelete

		if status < 400 && !isMutating {
			return
		}

		routePattern := ""
		if rctx := chi.RouteContext(req.Context()); rctx != nil {
			routePattern = rctx.RoutePattern()
		}
		safePath := redactPathForLog(req.URL.Path)
		if routePattern == "" {
			routePattern = safePath
		}
		attrs := []any{
			"method", req.Method,
			"route", routePattern,
			"path", safePath,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if safeQuery := redactQueryForLog(req.URL.RawQuery); safeQuery != "" {
			attrs = append(attrs, "query", safeQuery)
		}

		switch {
		case status >= 500:
			slog.ErrorContext(req.Context(), "http api request failed", attrs...)
		case status >= 400:
			slog.WarnContext(req.Context(), "http api client error", attrs...)
		default:
			slog.InfoContext(req.Context(), "http api mutation", attrs...)
		}
	})
}
