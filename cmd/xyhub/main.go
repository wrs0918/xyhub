package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	xyhub "github.com/wrs0918/xyhub"
	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/cli"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/mcp"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "healthcheck":
			runHealthcheck()
			return
		case "ctl":
			if err := cli.Run(args[1:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		case "serve":
			// fall through to serve
		case "-h", "--help", "help":
			fmt.Println("Usage: xyhub [serve | healthcheck | ctl <cmd>]")
			return
		}
	}

	runServer()
}

func runHealthcheck() {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	url := fmt.Sprintf("http://127.0.0.1:%s/api/health", port)
	hc := &http.Client{Timeout: 5 * time.Second}
	resp, err := hc.Get(url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck unexpected status: %d\n", resp.StatusCode)
		os.Exit(1)
	}
	os.Exit(0)
}

func runServer() {
	cfg := config.Load(".env")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := db.Open(ctx, cfg.SQLitePath())
	if err != nil {
		log.Fatalf("[xyhub] failed to open database: %v", err)
	}
	defer store.Close()

	if _, err := security.EnsureAPIToken(ctx, store, cfg); err != nil {
		log.Printf("[xyhub] warn: ensure api token: %v", err)
	}
	if len(cfg.AdminPassword) >= 8 {
		if _, err := security.EnsureAdminPasswordHash(ctx, store, cfg); err != nil {
			log.Printf("[xyhub] warn: ensure admin password hash: %v", err)
		}
	}

	notifySvc := notify.NewService(store)
	riskGuard := xianyu.NewRiskGuard(time.Duration(cfg.MutationMinIntervalSec*float64(time.Second)), func(c context.Context, event, title, md string) {
		notifySvc.Send(c, event, title, md, false)
	})

	connMgr := xianyu.NewConnectionManager(store, riskGuard, nil)

	webFS, err := xyhub.WebDistFS()
	if err != nil {
		log.Printf("[xyhub] warn: embedded web/dist unavailable: %v", err)
	}

	// Build API server first so FulfillSvc is wired cleanly, then attach MCP handler & WS callbacks.
	srv := api.NewServer(cfg, store, &api.Options{
		WebFS:     webFS,
		ConnMgr:   connMgr,
		RiskGuard: riskGuard,
		NotifySvc: notifySvc,
	})
	connMgr.SetOnMessage(srv.HandleLiveWSFrame)
	connMgr.OnSyncTooLong = func(_ context.Context, accountDBID int64) {
		srv.TriggerIncrementalChatSync(accountDBID)
		go func(accID int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			var cookie string
			if err := store.DB.QueryRowContext(bgCtx, `SELECT cookie FROM accounts WHERE id = ?`, accID).Scan(&cookie); err != nil || strings.TrimSpace(cookie) == "" {
				return
			}
			pageRes := xianyu.ListSellerOrders(bgCtx, cookie, 1, 20, nil, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, accID),
			})
			for _, node := range pageRes.Orders {
				_, _, _ = xianyu.UpsertSyncedOrder(bgCtx, store, accID, node, "live", false)
			}
		}(accountDBID)
	}
	srv.MCPHandler = mcp.NewHandler(cfg, store, srv.FulfillSvc, connMgr, riskGuard)

	scheduler := jobs.NewScheduler(cfg, store, srv.FulfillSvc, srv.Watchdog, riskGuard, notifySvc, connMgr)
	scheduler.Start(ctx)
	defer scheduler.Stop()

	if err := connMgr.StartAll(ctx); err != nil {
		log.Printf("[xyhub] warn: start IM connections: %v", err)
	}
	defer connMgr.StopAll(context.Background())

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           srv.Router(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		log.Printf("[xyhub] listening on http://%s", cfg.ListenAddr())
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[xyhub] server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("[xyhub] shutting down gracefully...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
}
