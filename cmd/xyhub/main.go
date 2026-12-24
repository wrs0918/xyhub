package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	xyhub "github.com/wrs0918/xyhub"
	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/cli"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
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
		case "decrypt-secrets":
			if err := cli.RunDecryptSecrets(args[1:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		case "serve":
			// fall through to serve
		case "-h", "--help", "help":
			fmt.Println("Usage: xyhub [serve | healthcheck | ctl <cmd> | decrypt-secrets [--db PATH] [--env PATH]]")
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
	bootStart := time.Now()
	cfg := config.Load(".env")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dbOpenStart := time.Now()
	store, err := db.Open(ctx, cfg.SQLitePath())
	if err != nil {
		slog.Error("failed to open sqlite database", "db_path", cfg.SQLitePath(), "error", err)
		os.Exit(1)
	}
	defer store.Close()
	slog.Info("sqlite database ready", "db_path", cfg.SQLitePath(), "duration_ms", time.Since(dbOpenStart).Milliseconds())

	if _, err := store.ConfigureSecrets(ctx, cfg.SecretKey, cfg.EncryptSecretsAtRest); err != nil {
		slog.Error("configure at-rest secret encryption failed", "error", err)
		os.Exit(1)
	}

	if _, err := security.EnsureAPIToken(ctx, store, cfg); err != nil {
		slog.Warn("ensure api token warning", "error", err)
	}
	if len(cfg.AdminPassword) >= 8 {
		if _, err := security.EnsureAdminPasswordHash(ctx, store, cfg); err != nil {
			slog.Warn("ensure admin password hash warning", "error", err)
		}
	}

	notifySvc := notify.NewService(store)
	riskGuard := xianyu.NewRiskGuard(time.Duration(cfg.MutationMinIntervalSec*float64(time.Second)), func(c context.Context, event, title, md string) {
		notifySvc.Send(c, event, title, md, false)
	}).BindStore(store)

	connMgr := xianyu.NewConnectionManager(store, riskGuard, nil)

	browserKeeper := xianyu.NewBrowserKeeper(xianyu.BrowserKeeperConfig{
		ProfileRoot: filepath.Join(cfg.DataDir, "browser_profile"),
		BrowserBin:  os.Getenv("BROWSER_BIN"),
	})
	xianyu.SetGlobalProxyStore(store)
	xianyu.SetDefaultBrowserKeeper(browserKeeper)
	defer browserKeeper.Close()
	if bkStatus := browserKeeper.Status(); bkStatus.Available {
		slog.Info("browser keeper ready", "browser_bin", bkStatus.BrowserBin, "profile_root", bkStatus.ProfileRoot)
	} else {
		slog.Info("browser keeper unavailable", "profile_root", bkStatus.ProfileRoot, "reason", bkStatus.Error)
	}

	webFS, err := xyhub.WebDistFS()
	if err != nil {
		slog.Warn("embedded web/dist unavailable", "error", err)
	}

	// Build API server first so FulfillSvc is wired cleanly, then start async worker pool, MCP handler & WS callbacks.
	srv := api.NewServer(cfg, store, &api.Options{
		WebFS:         webFS,
		ConnMgr:       connMgr,
		BrowserKeeper: browserKeeper,
		RiskGuard:     riskGuard,
		NotifySvc:     notifySvc,
	})
	if srv.FulfillSvc != nil {
		srv.FulfillSvc.StartWorkers(ctx, 8, 1024)
		defer srv.FulfillSvc.StopWorkers()
	}
	connMgr.SetOnMessage(srv.HandleLiveWSFrame)
	riskGuard.OnRecovery = func(_ context.Context, accountDBID int64, nickname string) {
		go func(accID int64, nick string) {
			recStart := time.Now()
			recCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			synced, fulfilled, recErr := jobs.RecoverAndFulfillMissedOrders(recCtx, store, connMgr, riskGuard, srv.FulfillSvc, notifySvc, accID)
			if recErr != nil {
				slog.Warn("recovery missed orders warning",
					"account_id", accID,
					"synced", synced,
					"fulfilled", fulfilled,
					"duration_ms", time.Since(recStart).Milliseconds(),
					"error", recErr,
				)
			}
			notifySvc.NotifyAccountRecovered(recCtx, nick, nick, fulfilled)
		}(accountDBID, nickname)
	}
	var syncTooLongInFlight sync.Map
	connMgr.OnSyncTooLong = func(_ context.Context, accountDBID int64) {
		srv.TriggerIncrementalChatSync(accountDBID)
		if _, loaded := syncTooLongInFlight.LoadOrStore(accountDBID, struct{}{}); loaded {
			return
		}
		go func(accID int64) {
			defer syncTooLongInFlight.Delete(accID)
			syncCtx, syncCancel := context.WithTimeout(ctx, 45*time.Second)
			var cookie string
			var autoDelivery bool
			if err := store.Reader().QueryRowContext(syncCtx, `SELECT cookie, auto_delivery FROM accounts WHERE id = ?`, accID).Scan(&cookie, &autoDelivery); err != nil || strings.TrimSpace(cookie) == "" {
				syncCancel()
				return
			}
			var decErr error
			if cookie, decErr = store.OpenCookie(cookie); decErr != nil || strings.TrimSpace(cookie) == "" {
				if decErr != nil {
					slog.Warn("sync-too-long decrypt account cookie failed", "account_id", accID, "error", decErr)
				}
				syncCancel()
				return
			}
			autoEnabled, _ := store.IsAutomationEnabled(syncCtx, cfg.AutomationEnabled)
			pageRes := xianyu.ListSellerOrders(syncCtx, cookie, 1, 20, nil, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, accID),
			})
			var eligible []*db.Order
			for _, node := range pageRes.Orders {
				ord, _, err := xianyu.UpsertSyncedOrder(syncCtx, store, accID, node, "live", false)
				if err == nil && ord != nil && autoEnabled && autoDelivery && srv.FulfillSvc != nil && xianyu.ShouldTriggerAutoFulfill(ord) {
					eligible = append(eligible, ord)
				}
			}
			syncCancel()

			// Execute each Fulfill under its own decoupled 60s context so slow MTOP sync never truncates fulfillment.
			for _, ord := range eligible {
				if ctx.Err() != nil {
					return
				}
				fStart := time.Now()
				fCtx, fCancel := context.WithTimeout(ctx, 60*time.Second)
				_, fErr := srv.FulfillSvc.Fulfill(fCtx, ord.ID, fulfillment.FulfillOptions{Actor: "system_ws"})
				fCancel()
				if fErr != nil {
					slog.Warn("sync-too-long auto-fulfill failed",
						"order_no", ord.OrderNo,
						"account_id", accID,
						"error_category", fulfillment.ExtractErrorCategory(fErr),
						"duration_ms", time.Since(fStart).Milliseconds(),
						"error", fErr,
					)
				}
			}
		}(accountDBID)
	}
	srv.MCPHandler = mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc:   srv.FulfillSvc,
		ConnMgr:      connMgr,
		RiskGuard:    riskGuard,
		Watchdog:     srv.Watchdog,
		NotifySvc:    notifySvc,
		SupplierOpts: srv.SupplierOpts,
	})

	notifySvc.StartWeComBotDaemon(ctx, buildWeComBotHandler(cfg, store, connMgr, riskGuard, srv.FulfillSvc, notifySvc))

	scheduler := jobs.NewScheduler(cfg, store, srv.FulfillSvc, srv.Watchdog, riskGuard, notifySvc, connMgr)
	scheduler.Start(ctx)
	defer scheduler.Stop()

	if err := connMgr.StartAll(ctx); err != nil {
		slog.Warn("start IM connections warning", "error", err)
	}
	defer connMgr.StopAll(context.Background())

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           srv.Router(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		slog.Info("xyhub server listening", "addr", cfg.ListenAddr(), "startup_duration_ms", time.Since(bootStart).Milliseconds())
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server fatal error", "addr", cfg.ListenAddr(), "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdownStart := time.Now()
	slog.Info("xyhub shutting down gracefully")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Warn("http server shutdown warning", "duration_ms", time.Since(shutdownStart).Milliseconds(), "error", err)
	}
}

func buildWeComBotHandler(
	cfg *config.Settings,
	store *db.Store,
	connMgr *xianyu.ConnectionManager,
	riskGuard *xianyu.RiskGuard,
	fulfillSvc *fulfillment.Service,
	notifySvc *notify.Service,
) func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string {
	return func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string {
		cmd := strings.ToLower(strings.TrimSpace(text))
		switch cmd {
		case "状态", "status":
			return handleWeComStatusCmd(ctx, cfg, store, connMgr)
		case "保活", "续期":
			return handleWeComKeepAliveCmd(ctx, store, riskGuard)
		case "重登", "扫码", "login":
			return handleWeComReloginCmd(ctx, store, connMgr, riskGuard, fulfillSvc, notifySvc, reply)
		case "待发货", "补发":
			return handleWeComRecoverOrdersCmd(ctx, store, connMgr, riskGuard, fulfillSvc, notifySvc)
		case "暂停增长", "stop-growth":
			return handleWeComGrowthSwitchCmd(ctx, store, false)
		case "开启增长", "start-growth":
			return handleWeComGrowthSwitchCmd(ctx, store, true)
		case "暂停扩品", "stop-autolist":
			return handleWeComAutolistSwitchCmd(ctx, store, false)
		case "开启扩品", "start-autolist":
			return handleWeComAutolistSwitchCmd(ctx, store, true)
		case "帮助", "help", "?":
			return weComHelpMarkdown()
		default:
			return "未识别指令 `" + strings.TrimSpace(text) + "`。\n\n" + weComHelpMarkdown()
		}
	}
}

func weComHelpMarkdown() string {
	return "**🤖 xyhub 手机远程运维指令**\n" +
		"> `状态` / `status` — 查看账号在线/保活状态、待发货订单与自动化开关\n" +
		"> `保活` / `续期` — 立即对全部启用账号执行会话续期\n" +
		"> `重登` / `扫码` / `login` — 生成手机端免电脑重登链接并自动监听恢复\n" +
		"> `待发货` / `补发` — 同步订单并自动补发 24h 内未发货订单\n" +
		"> `暂停增长` / `开启增长` — 一键紧急熔断或恢复主动增长实验（暂停增长会同步停掉自动扩品）\n" +
		"> `暂停扩品` / `开启扩品` — 单独暂停或恢复 Phase A 自动扩品上架\n" +
		"> `帮助` / `help` — 查看指令列表"
}

func handleWeComGrowthSwitchCmd(ctx context.Context, store *db.Store, enable bool) string {
	val := "false"
	label := "已暂停"
	if enable {
		val = "true"
		label = "已开启"
	}
	if err := store.SetSetting(ctx, "growth_autopilot_enabled", val); err != nil {
		return "❌ 切换主动增长开关失败：" + err.Error()
	}
	_ = store.LogAudit(ctx, "wecom_bot", "growth_autopilot.toggle", label)
	if !enable {
		if err := store.SetSetting(ctx, "autolist_enabled", "false"); err != nil {
			return "❌ 暂停自动扩品失败：" + err.Error()
		}
		_ = store.LogAudit(ctx, "wecom_bot", "autolist.toggle", "随暂停增长同步暂停")
		return "⏸️ **主动增长与自动扩品已紧急暂停**（`growth_autopilot_enabled=false`，`autolist_enabled=false`）。\n> 所有自动实验、主动调价、重发与自动扩品上架已停止；基础订单同步、AI 客服与自动发货**不受影响**。"
	}
	return "▶️ **主动增长已恢复开启**（`growth_autopilot_enabled=true`）。\n> 自动扩品保持当前独立开关状态；如需恢复请单独发送 `开启扩品`。"
}

func handleWeComAutolistSwitchCmd(ctx context.Context, store *db.Store, enable bool) string {
	val := "false"
	label := "已暂停"
	if enable {
		val = "true"
		label = "已开启"
	}
	if err := store.SetSetting(ctx, "autolist_enabled", val); err != nil {
		return "❌ 切换自动扩品开关失败：" + err.Error()
	}
	if enable {
		if err := store.SetSetting(ctx, "autolist_paused_reason", ""); err != nil {
			slog.Warn("clear autolist_paused_reason failed", "error", err)
		}
	}
	_ = store.LogAudit(ctx, "wecom_bot", "autolist.toggle", label)
	if !enable {
		return "⏸️ **自动扩品已暂停**（`autolist_enabled=false`）。\n> 不会再自动上架新商品；订单同步、AI 客服与自动发货**不受影响**。"
	}
	return "▶️ **自动扩品已开启**（`autolist_enabled=true`）。\n> 仅在 `24小时自动发货` 总开关开启、08:30–22:30 CST 且未达日/在售上限时限速上架。"
}

func handleWeComStatusCmd(ctx context.Context, cfg *config.Settings, store *db.Store, connMgr *xianyu.ConnectionManager) string {
	autoEnabled, _ := store.IsAutomationEnabled(ctx, cfg.AutomationEnabled)
	autoText := "关闭"
	if autoEnabled {
		autoText = "开启"
	}
	growthEnabled, _ := store.IsGrowthAutopilotEnabled(ctx, false)
	growthText := "关闭"
	if growthEnabled {
		growthText = "开启"
	}
	autolistEnabled, _ := store.IsAutolistEnabled(ctx, false)
	autolistText := "关闭"
	if autolistEnabled {
		autolistText = "开启"
	}

	nowUTC := db.NowUTC()
	cutoffProc3m := db.FormatUTCTime(nowUTC.Add(-3 * time.Minute))
	cutoffFailed90s := db.FormatUTCTime(nowUTC.Add(-90 * time.Second))
	cutoffPending20s := db.FormatUTCTime(nowUTC.Add(-20 * time.Second))

	var pendingCount int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM orders o
		LEFT JOIN fulfillments f ON f.order_id = o.id
		WHERE o.is_history = 0
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND (
		      (
		          LOWER(o.status) IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款')
		          AND (
		              f.id IS NULL
		              OR f.status = 'pending'
		              OR (f.status = 'processing' AND f.updated_at <= ?)
		              OR (f.status = 'failed' AND f.updated_at <= ?)
		          )
		      )
		      OR (
		          LOWER(o.status) IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款', 'shipped')
		          AND f.status IN ('delivery_pending', 'webhook_pending')
		          AND f.updated_at <= ?
		      )
		  )
	`, cutoffProc3m, cutoffFailed90s, cutoffPending20s).Scan(&pendingCount); err != nil {
		slog.Warn("wecom status count pending orders failed", "error", err)
	}

	var sb strings.Builder
	sb.WriteString("**📊 xyhub 系统运行状态**\n")
	sb.WriteString(fmt.Sprintf("> 自动履约开关：**%s** | 主动增长开关：**%s** | 自动扩品开关：**%s** | 待发货订单：**%d** 笔\n", autoText, growthText, autolistText, pendingCount))

	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, account_id, nickname, cookie_status, enabled,
		       COALESCE(keepalive_status, 'unknown'), COALESCE(last_keepalive_at, '')
		FROM accounts
		WHERE seller_type != 'channel'
		ORDER BY id ASC
	`)
	if err == nil {
		defer rows.Close()
		count := 0
		for rows.Next() {
			var id int64
			var acctID, nick, cookieStatus, kaStatus, lastKA string
			var enabled bool
			if rows.Scan(&id, &acctID, &nick, &cookieStatus, &enabled, &kaStatus, &lastKA) != nil {
				continue
			}
			count++
			name := strings.TrimSpace(nick)
			if name == "" {
				name = strings.TrimSpace(acctID)
			}
			wsOK := connMgr != nil && connMgr.IsConnected(id) && cookieStatus != "expired"
			icon := "🟢"
			if !enabled {
				icon = "⚪"
			} else if cookieStatus == "expired" || cookieStatus == "risk_control" || !wsOK {
				icon = "🔴"
			}
			sb.WriteString(fmt.Sprintf("\n%s **%s** (ID:%d)\n> 登录态：`%s` | WS：`%v` | 保活：`%s`",
				icon, name, id, cookieStatus, wsOK, kaStatus))
			if lastKA != "" {
				sb.WriteString(fmt.Sprintf(" (%s)", lastKA))
			}
			if rawPause, found, _ := store.GetSetting(ctx, fmt.Sprintf("polish_risk_paused_until_%d", id), ""); found && strings.TrimSpace(rawPause) != "" {
				if until, pErr := db.ParseUTCTime(rawPause); pErr == nil && until.After(nowUTC) {
					reason, _, _ := store.GetSetting(ctx, fmt.Sprintf("polish_risk_reason_%d", id), "")
					sb.WriteString(fmt.Sprintf("\n> ⚠️ 自动擦亮已风控自停（%s），发货不受影响", strings.TrimSpace(reason)))
				}
			}
		}
		if rErr := rows.Err(); rErr != nil {
			slog.Warn("wecom status iterate accounts warning", "error", rErr)
		}
		if count == 0 {
			sb.WriteString("\n> 暂无闲鱼账号")
		}
	}
	return sb.String()
}

func handleWeComKeepAliveCmd(ctx context.Context, store *db.Store, riskGuard *xianyu.RiskGuard) string {
	type acctInfo struct {
		id        int64
		nick, aID string
	}
	accts, err := func() ([]acctInfo, error) {
		rows, qErr := store.Reader().QueryContext(ctx, `
			SELECT id, nickname, account_id FROM accounts
			WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
			ORDER BY id ASC
		`)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()
		var list []acctInfo
		for rows.Next() {
			var a acctInfo
			if rows.Scan(&a.id, &a.nick, &a.aID) == nil {
				list = append(list, a)
			}
		}
		return list, rows.Err()
	}()
	if err != nil {
		return "查询账号失败：" + err.Error()
	}
	if len(accts) == 0 {
		return "暂无已启用的闲鱼账号可执行保活。"
	}

	var sb strings.Builder
	sb.WriteString("**🔋 闲鱼账号保活续期结果**\n")
	for _, a := range accts {
		name := strings.TrimSpace(a.nick)
		if name == "" {
			name = strings.TrimSpace(a.aID)
		}
		res := xianyu.RenewAccountSession(ctx, store, riskGuard, a.id, nil)
		if res != nil && res.Success {
			rotated := ""
			if res.CookieRotated {
				rotated = "（已轮换新 Cookie）"
			}
			sb.WriteString(fmt.Sprintf("\n✅ **%s**：保活成功%s — %s", name, rotated, res.Message))
		} else {
			msg := "未知错误"
			if res != nil {
				msg = res.Message
			}
			sb.WriteString(fmt.Sprintf("\n❌ **%s**：保活失败 — %s（可回复「重登」快速恢复）", name, msg))
		}
	}
	return sb.String()
}

func handleWeComReloginCmd(
	ctx context.Context,
	store *db.Store,
	connMgr *xianyu.ConnectionManager,
	riskGuard *xianyu.RiskGuard,
	fulfillSvc *fulfillment.Service,
	notifySvc *notify.Service,
	reply func(md string),
) string {
	res, err := xianyu.StartQRLogin(ctx, nil)
	if err != nil {
		return "❌ 生成闲鱼登录二维码失败：" + err.Error()
	}

	jumpURL := xianyu.BuildXianyuAppJumpURL(res.QRContent)
	state := res.State

	go func() {
		pollCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		scannedNotified := false

		for {
			select {
			case <-pollCtx.Done():
				reply("⌛ 扫码重登已超时（3分钟），如需继续请重新回复「重登」。")
				return
			case <-ticker.C:
				poll := xianyu.PollQRLogin(pollCtx, &state, nil)
				if poll == nil {
					continue
				}
				if poll.State != nil {
					state = *poll.State
				}
				switch poll.Status {
				case "waiting":
					continue
				case "scanned":
					if !scannedNotified {
						scannedNotified = true
						reply("📱 已检测到扫码，请在手机闲鱼 App 中点击「确认登录」...")
					}
				case "expired", "error":
					reply("❌ 扫码重登未完成：" + poll.Message)
					return
				case "confirmed":
					nowStr := db.FormatUTCTime(db.NowUTC())
					sealedCookie, sealErr := store.SealCookie(poll.Cookie)
					if sealErr != nil {
						slog.Warn("wecom relogin encrypt account cookie failed", "account_id", poll.AccountID, "error", sealErr)
						reply(fmt.Sprintf("❌ 扫码重登完成（账号 %s），但 Cookie 加密失败，请在后台检查后重试。", poll.Nickname))
						return
					}
					var targetID int64
					dbWriteOK := false
					err := store.DB.QueryRowContext(pollCtx, `SELECT id FROM accounts WHERE account_id = ? LIMIT 1`, poll.AccountID).Scan(&targetID)
					if errors.Is(err, sql.ErrNoRows) {
						insRes, insErr := store.DB.ExecContext(pollCtx, `
							INSERT INTO accounts (account_id, nickname, cookie, enabled, auto_delivery, cookie_status, created_at, updated_at)
							VALUES (?, ?, ?, 1, 1, 'valid', ?, ?)
						`, poll.AccountID, poll.Nickname, sealedCookie, nowStr, nowStr)
						if insErr != nil {
							slog.Warn("wecom relogin insert account failed", "account_id", poll.AccountID, "error", insErr)
						} else if id, idErr := insRes.LastInsertId(); idErr == nil && id > 0 {
							targetID = id
							dbWriteOK = true
						}
					} else if err == nil && targetID > 0 {
						if _, uErr := store.DB.ExecContext(pollCtx, `
							UPDATE accounts
							SET cookie = ?, nickname = COALESCE(NULLIF(?, ''), nickname),
							    cookie_status = 'valid', last_error = '', updated_at = ?
							WHERE id = ?
						`, sealedCookie, poll.Nickname, nowStr, targetID); uErr != nil {
							slog.Warn("wecom relogin update account cookie failed", "account_id", targetID, "error", uErr)
						} else {
							dbWriteOK = true
						}
					} else if err != nil {
						slog.Warn("wecom relogin query account failed", "account_id", poll.AccountID, "error", err)
					}

					if targetID > 0 && dbWriteOK {
						if connMgr != nil {
							connMgr.ForceReconnect(pollCtx, targetID)
						}
						recStart := time.Now()
						synced, fulfilled, recErr := jobs.RecoverAndFulfillMissedOrders(pollCtx, store, connMgr, riskGuard, fulfillSvc, notifySvc, targetID)
						if recErr != nil {
							slog.Warn("wecom relogin recover orders warning",
								"account_id", targetID,
								"synced", synced,
								"fulfilled", fulfilled,
								"duration_ms", time.Since(recStart).Milliseconds(),
								"error", recErr,
							)
						}
						reply(fmt.Sprintf("✅ 扫码重登成功！账号 **%s** 已恢复上线（同步订单 %d 笔，自动补发 %d 笔）。", poll.Nickname, synced, fulfilled))
					} else {
						reply(fmt.Sprintf("❌ 扫码重登完成（账号 %s），但 Cookie 写入数据库失败，请在后台检查后重试。", poll.Nickname))
					}
					return
				}
			}
		}
	}()

	var sb strings.Builder
	sb.WriteString("**📱 闲鱼手机端免电脑一键重登**\n")
	if res.QRURL != "" {
		sb.WriteString(fmt.Sprintf("\n[📱 点击唤起闲鱼 App 确认登录](%s)\n", res.QRURL))
	}
	if jumpURL != "" {
		sb.WriteString(fmt.Sprintf("\n闲鱼直达链接（Safari/系统浏览器打开）：\n`%s`\n", jumpURL))
	}
	sb.WriteString("\n> 请在 **3 分钟内** 完成确认登录，成功后系统将自动重连 WS 并补发漏单。")
	return sb.String()
}

func handleWeComRecoverOrdersCmd(
	ctx context.Context,
	store *db.Store,
	connMgr *xianyu.ConnectionManager,
	riskGuard *xianyu.RiskGuard,
	fulfillSvc *fulfillment.Service,
	notifySvc *notify.Service,
) string {
	type acctInfo struct {
		id        int64
		nick, aID string
	}
	accts, err := func() ([]acctInfo, error) {
		rows, qErr := store.Reader().QueryContext(ctx, `
			SELECT id, nickname, account_id FROM accounts
			WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
			ORDER BY id ASC
		`)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()
		var list []acctInfo
		for rows.Next() {
			var a acctInfo
			if rows.Scan(&a.id, &a.nick, &a.aID) == nil {
				list = append(list, a)
			}
		}
		return list, rows.Err()
	}()
	if err != nil {
		return "查询账号失败：" + err.Error()
	}
	if len(accts) == 0 {
		return "暂无已启用的闲鱼账号。"
	}

	var sb strings.Builder
	sb.WriteString("**📦 漏单扫描与自动补发结果**\n")
	totalSynced, totalFulfilled := 0, 0
	for _, a := range accts {
		name := strings.TrimSpace(a.nick)
		if name == "" {
			name = strings.TrimSpace(a.aID)
		}
		synced, fulfilled, rErr := jobs.RecoverAndFulfillMissedOrders(ctx, store, connMgr, riskGuard, fulfillSvc, notifySvc, a.id)
		totalSynced += synced
		totalFulfilled += fulfilled
		if rErr != nil {
			sb.WriteString(fmt.Sprintf("\n⚠️ **%s**：同步 %d 笔，补发 %d 笔（同步告警：%v）", name, synced, fulfilled, rErr))
		} else {
			sb.WriteString(fmt.Sprintf("\n✅ **%s**：同步 %d 笔，补发 %d 笔", name, synced, fulfilled))
		}
	}
	sb.WriteString(fmt.Sprintf("\n\n> 合计：同步 **%d** 笔，自动补发 **%d** 笔", totalSynced, totalFulfilled))
	return sb.String()
}
