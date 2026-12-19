package xianyu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	defaultGoofishIMURL        = "https://www.goofish.com/im"
	defaultBrowserIdleTimeout  = 5 * time.Minute
	defaultBrowserRefreshWait  = 8 * time.Second
	browserViewportW           = 1280
	browserViewportH           = 800
	cdpMaxReadBytes            = 32 * 1024 * 1024 // 32 MiB for full PNG screenshots
	profileLastRefreshFilename = ".last_refresh"
)

// BrowserKeeperConfig configures the persistent Chromium session keeper.
type BrowserKeeperConfig struct {
	ProfileRoot   string
	BrowserBin    string
	IdleTimeout   time.Duration
	MaxConcurrent int
}

const defaultBrowserMaxConcurrent = 2

// BrowserKeeperStatus reports runtime availability and profile inventory.
type BrowserKeeperStatus struct {
	Available        bool             `json:"available"`
	BrowserBin       string           `json:"browser_bin,omitempty"`
	ProfileRoot      string           `json:"profile_root"`
	ActiveSessions   []int64          `json:"active_sessions"`
	ProfiledAccounts map[int64]string `json:"profiled_accounts"`
	Error            string           `json:"error,omitempty"`
}

// BrowserRefreshResult summarizes a headless browser session wakeup & cookie sync.
type BrowserRefreshResult struct {
	Success       bool   `json:"success"`
	AccountID     int64  `json:"account_id"`
	CookieRotated bool   `json:"cookie_rotated"`
	CookiesCount  int    `json:"cookies_count"`
	LoggedIn      bool   `json:"logged_in"`
	RiskBlocked   bool   `json:"risk_blocked"`
	CurrentURL    string `json:"current_url"`
	Message       string `json:"message"`
	DurationMs    int64  `json:"duration_ms"`
}

// BrowserInteractiveState represents a live screenshot & login state of an interactive browser session.
type BrowserInteractiveState struct {
	Active        bool   `json:"active"`
	AccountID     int64  `json:"account_id"`
	ViewportW     int    `json:"viewport_w"`
	ViewportH     int    `json:"viewport_h"`
	CurrentURL    string `json:"current_url"`
	Title         string `json:"title"`
	LoggedIn      bool   `json:"logged_in"`
	Synced        bool   `json:"synced"`
	AccountKey    string `json:"account_key,omitempty"`
	Nickname      string `json:"nickname,omitempty"`
	CookiesCount  int    `json:"cookies_count"`
	ScreenshotB64 string `json:"screenshot_b64,omitempty"`
	Message       string `json:"message,omitempty"`
	ExpiresInSec  int    `json:"expires_in_sec"`
}

// BrowserAction describes a user interaction forwarded to the interactive Chromium tab.
type BrowserAction struct {
	Type string  `json:"type"`
	X    float64 `json:"x,omitempty"`
	Y    float64 `json:"y,omitempty"`
	ToX  float64 `json:"to_x,omitempty"`
	ToY  float64 `json:"to_y,omitempty"`
	Text string  `json:"text,omitempty"`
	Key  string  `json:"key,omitempty"`
	URL  string  `json:"url,omitempty"`
}

var (
	defaultBrowserKeeperMu sync.RWMutex
	defaultBrowserKeeper   *BrowserKeeper
)

// DefaultBrowserKeeper returns the process-wide default BrowserKeeper instance, if configured.
func DefaultBrowserKeeper() *BrowserKeeper {
	defaultBrowserKeeperMu.RLock()
	defer defaultBrowserKeeperMu.RUnlock()
	return defaultBrowserKeeper
}

// SetDefaultBrowserKeeper sets the process-wide default BrowserKeeper instance.
func SetDefaultBrowserKeeper(bk *BrowserKeeper) {
	defaultBrowserKeeperMu.Lock()
	defaultBrowserKeeper = bk
	defaultBrowserKeeperMu.Unlock()
}

// directLoopbackHTTPClient avoids HTTP_PROXY/HTTPS_PROXY when speaking CDP to 127.0.0.1.
var directLoopbackHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	},
	Timeout: 10 * time.Second,
}

var taobaoSharedCookieKeys = map[string]bool{
	"cookie2":    true,
	"unb":        true,
	"munb":       true,
	"_tb_token_": true,
	"sgcookie":   true,
	"csg":        true,
	"t":          true,
}

// BrowserKeeper manages per-account persistent Chromium profiles and CDP sessions.
type BrowserKeeper struct {
	profileRoot string
	browserBin  string
	available   bool
	initErr     string
	idleTimeout   time.Duration
	refreshWait   time.Duration
	actionDelay   time.Duration
	maxConcurrent int
	sem           chan struct{}

	// launchFn can be overridden in unit tests to connect to a mock CDP WebSocket server.
	launchFn func(ctx context.Context, accountDBID int64, profileDir string) (*browserProcess, error)

	mu           sync.Mutex
	accountLocks map[int64]*sync.Mutex
	sessions     map[int64]*interactiveSession
	closed       bool
	reaperStop   chan struct{}
	reaperDone   chan struct{}
}

type interactiveSession struct {
	accountID        int64
	profileDir       string
	proc             *browserProcess
	createdAt        time.Time
	lastUsedUnixNano atomic.Int64
	everSynced       bool
}

func (s *interactiveSession) touch() {
	s.lastUsedUnixNano.Store(time.Now().UnixNano())
}

func (s *interactiveSession) lastUsed() time.Time {
	return time.Unix(0, s.lastUsedUnixNano.Load())
}

// NewBrowserKeeper creates a BrowserKeeper, discovering a local Chromium/Chrome binary
// and starting an idle-session reaper goroutine.
func NewBrowserKeeper(cfg BrowserKeeperConfig) *BrowserKeeper {
	profileRoot := strings.TrimSpace(cfg.ProfileRoot)
	if profileRoot == "" {
		profileRoot = filepath.Join(os.TempDir(), "xyhub-browser-profile")
	}
	profileRoot = filepath.Clean(profileRoot)

	idleTimeout := cfg.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultBrowserIdleTimeout
	}

	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		if raw := strings.TrimSpace(os.Getenv("BROWSER_MAX_CONCURRENT")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				maxConcurrent = n
			}
		}
	}
	if maxConcurrent <= 0 {
		maxConcurrent = defaultBrowserMaxConcurrent
	}
	if maxConcurrent > 16 {
		maxConcurrent = 16
	}

	bin, ok, errMsg := discoverBrowserBinary(cfg.BrowserBin)

	bk := &BrowserKeeper{
		profileRoot:   profileRoot,
		browserBin:    bin,
		available:     ok,
		initErr:       errMsg,
		idleTimeout:   idleTimeout,
		refreshWait:   defaultBrowserRefreshWait,
		actionDelay:   180 * time.Millisecond,
		maxConcurrent: maxConcurrent,
		sem:           make(chan struct{}, maxConcurrent),
		accountLocks:  make(map[int64]*sync.Mutex),
		sessions:      make(map[int64]*interactiveSession),
		reaperStop:    make(chan struct{}),
		reaperDone:    make(chan struct{}),
	}
	bk.launchFn = bk.launchChromium

	go bk.reapIdleLoop()
	return bk
}

func discoverBrowserBinary(explicitBin string) (bin string, ok bool, errMsg string) {
	if trimmed := strings.TrimSpace(explicitBin); trimmed != "" {
		if resolved, found := checkBrowserExecutable(trimmed); found {
			return resolved, true, ""
		}
		return "", false, fmt.Sprintf("指定的浏览器可执行文件不存在或不可执行: %s", trimmed)
	}
	if envBin := strings.TrimSpace(os.Getenv("BROWSER_BIN")); envBin != "" {
		if resolved, found := checkBrowserExecutable(envBin); found {
			return resolved, true, ""
		}
		return "", false, fmt.Sprintf("环境变量 BROWSER_BIN 指向的浏览器不存在或不可执行: %s", envBin)
	}

	candidates := []string{
		"chromium-browser",
		"chromium",
		"google-chrome",
		"google-chrome-stable",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	}
	for _, cand := range candidates {
		if resolved, found := checkBrowserExecutable(cand); found {
			return resolved, true, ""
		}
	}
	return "", false, "未检测到系统 Chromium/Chrome 浏览器"
}

func checkBrowserExecutable(bin string) (string, bool) {
	if bin == "" {
		return "", false
	}
	if filepath.IsAbs(bin) || strings.ContainsRune(bin, os.PathSeparator) {
		fi, err := os.Stat(bin)
		if err != nil || fi.IsDir() {
			return "", false
		}
		if fi.Mode().Perm()&0o111 == 0 {
			return "", false
		}
		return bin, true
	}
	p, err := exec.LookPath(bin)
	if err != nil || p == "" {
		return "", false
	}
	return p, true
}

// Available reports whether a usable Chromium/Chrome binary was discovered.
func (bk *BrowserKeeper) Available() bool {
	if bk == nil {
		return false
	}
	bk.mu.Lock()
	defer bk.mu.Unlock()
	return bk.available && !bk.closed
}

// HasProfile reports whether accountDBID has an initialized persistent browser profile
// (marked by a successful login or refresh).
func (bk *BrowserKeeper) HasProfile(accountDBID int64) bool {
	if bk == nil || accountDBID <= 0 {
		return false
	}
	marker := filepath.Join(bk.accountProfileDir(accountDBID), profileLastRefreshFilename)
	fi, err := os.Stat(marker)
	return err == nil && !fi.IsDir()
}

// Status returns the current runtime status, active interactive session IDs, and profiled accounts.
func (bk *BrowserKeeper) Status() BrowserKeeperStatus {
	st := BrowserKeeperStatus{
		ActiveSessions:   []int64{},
		ProfiledAccounts: make(map[int64]string),
	}
	if bk == nil {
		st.Error = "BrowserKeeper 未初始化"
		return st
	}

	bk.mu.Lock()
	st.Available = bk.available && !bk.closed
	st.BrowserBin = bk.browserBin
	st.ProfileRoot = bk.profileRoot
	if !st.Available {
		st.Error = firstNonEmpty(bk.initErr, "托管浏览器不可用")
	}
	for id, sess := range bk.sessions {
		if sess != nil && sess.proc != nil && !sess.proc.isDead() {
			st.ActiveSessions = append(st.ActiveSessions, id)
		}
	}
	bk.mu.Unlock()

	sort.Slice(st.ActiveSessions, func(i, j int) bool { return st.ActiveSessions[i] < st.ActiveSessions[j] })

	entries, err := os.ReadDir(bk.profileRoot)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "acc_") {
				continue
			}
			idStr := strings.TrimPrefix(entry.Name(), "acc_")
			accID, parseErr := strconv.ParseInt(idStr, 10, 64)
			if parseErr != nil || accID <= 0 {
				continue
			}
			markerPath := filepath.Join(bk.profileRoot, entry.Name(), profileLastRefreshFilename)
			raw, readErr := os.ReadFile(markerPath)
			if readErr != nil {
				continue
			}
			ts := strings.TrimSpace(string(raw))
			if ts == "" {
				if fi, statErr := os.Stat(markerPath); statErr == nil {
					ts = db.FormatUTCTime(fi.ModTime().UTC())
				}
			}
			if ts != "" {
				st.ProfiledAccounts[accID] = ts
			}
		}
	}
	return st
}

// Close shuts down the idle reaper and terminates all active Chromium processes cleanly.
func (bk *BrowserKeeper) Close() {
	if bk == nil {
		return
	}

	bk.mu.Lock()
	if bk.closed {
		bk.mu.Unlock()
		return
	}
	bk.closed = true
	close(bk.reaperStop)
	ids := make([]int64, 0, len(bk.sessions))
	for id := range bk.sessions {
		ids = append(ids, id)
	}
	bk.mu.Unlock()

	<-bk.reaperDone

	for _, id := range ids {
		bk.StopInteractive(id)
	}
}

func (bk *BrowserKeeper) accountProfileDir(accountDBID int64) string {
	return filepath.Join(bk.profileRoot, fmt.Sprintf("acc_%d", accountDBID))
}

func (bk *BrowserKeeper) getAccountLock(accountDBID int64) *sync.Mutex {
	bk.mu.Lock()
	defer bk.mu.Unlock()
	mu, ok := bk.accountLocks[accountDBID]
	if !ok {
		mu = &sync.Mutex{}
		bk.accountLocks[accountDBID] = mu
	}
	return mu
}

func (bk *BrowserKeeper) writeLastRefreshMarker(profileDir string) {
	if profileDir == "" {
		return
	}
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return
	}
	ts := db.FormatUTCTime(db.NowUTC())
	_ = os.WriteFile(filepath.Join(profileDir, profileLastRefreshFilename), []byte(ts+"\n"), 0o644)
}

func (bk *BrowserKeeper) reapIdleLoop() {
	defer close(bk.reaperDone)
	interval := bk.idleTimeout / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-bk.reaperStop:
			return
		case <-ticker.C:
			bk.reapExpiredSessions()
		}
	}
}

func (bk *BrowserKeeper) reapExpiredSessions() {
	now := time.Now()
	bk.mu.Lock()
	var expired []int64
	for id, sess := range bk.sessions {
		if sess == nil || sess.proc == nil || sess.proc.isDead() || now.Sub(sess.lastUsed()) >= bk.idleTimeout {
			expired = append(expired, id)
		}
	}
	bk.mu.Unlock()

	for _, id := range expired {
		acctMu := bk.getAccountLock(id)
		acctMu.Lock()
		bk.mu.Lock()
		sess, ok := bk.sessions[id]
		if ok && (sess == nil || sess.proc == nil || sess.proc.isDead() || time.Since(sess.lastUsed()) >= bk.idleTimeout) {
			delete(bk.sessions, id)
		} else {
			sess = nil
		}
		bk.mu.Unlock()
		if sess != nil && sess.proc != nil {
			slog.Info("browser keeper reaped idle interactive session", "account_id", id)
			sess.proc.close()
		}
		acctMu.Unlock()
	}
}

type accountDBSnapshot struct {
	accountKey   string
	nickname     string
	cookie       string
	cookieStatus string
}

func loadAccountSnapshot(ctx context.Context, store *db.Store, accountDBID int64) (accountDBSnapshot, error) {
	var snap accountDBSnapshot
	if store == nil || store.DB == nil || accountDBID <= 0 {
		return snap, nil
	}
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(account_id, ''), COALESCE(nickname, ''), COALESCE(cookie, ''), COALESCE(cookie_status, '')
		FROM accounts WHERE id = ?
	`, accountDBID).Scan(&snap.accountKey, &snap.nickname, &snap.cookie, &snap.cookieStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return snap, fmt.Errorf("账号 %d 不存在", accountDBID)
	}
	if err != nil {
		return snap, err
	}
	if snap.cookie, err = store.OpenCookie(snap.cookie); err != nil {
		return snap, fmt.Errorf("解密账号 %d Cookie 失败: %w", accountDBID, err)
	}
	return snap, nil
}

// RefreshAccount launches a short-lived headless Chromium using the account's persistent
// user-data-dir, visits Goofish IM so Passport/Havana/MTOP JS refreshes long-lived cookies,
// harvests updated cookies, and persists them into SQLite.
func (bk *BrowserKeeper) RefreshAccount(ctx context.Context, store *db.Store, accountDBID int64) *BrowserRefreshResult {
	start := time.Now()
	res := &BrowserRefreshResult{
		AccountID: accountDBID,
	}
	defer func() {
		res.DurationMs = time.Since(start).Milliseconds()
	}()

	if bk == nil || !bk.Available() {
		errMsg := "托管浏览器不可用"
		if bk != nil && bk.initErr != "" {
			errMsg = bk.initErr
		}
		res.Message = errMsg
		return res
	}
	if accountDBID <= 0 {
		res.Message = "无效的账号 ID"
		return res
	}

	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	snap, snapErr := loadAccountSnapshot(ctx, store, accountDBID)
	if snapErr != nil {
		res.Message = snapErr.Error()
		return res
	}

	// If an interactive session is already active for this account, do NOT launch a second Chromium
	// against the same user-data-dir. Instead harvest cookies read-only from the live session.
	bk.mu.Lock()
	existingSess := bk.sessions[accountDBID]
	bk.mu.Unlock()
	if existingSess != nil && existingSess.proc != nil && !existingSess.proc.isDead() {
		return bk.refreshFromLiveSessionLocked(ctx, store, existingSess, snap, start)
	}

	profileDir := bk.accountProfileDir(accountDBID)
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		res.Message = "创建浏览器配置目录失败: " + err.Error()
		return res
	}
	removeStaleProfileLocks(profileDir)

	proc, err := bk.launchWithSlot(ctx, accountDBID, profileDir)
	if err != nil {
		res.Message = "启动托管浏览器失败: " + err.Error()
		return res
	}
	defer proc.close()

	if err := initStealthPage(ctx, proc.cdp); err != nil {
		res.Message = "初始化浏览器页面失败: " + err.Error()
		return res
	}

	// Seed missing DB cookies without clobbering fresher cookies already in the persistent profile.
	if strings.TrimSpace(snap.cookie) != "" {
		if err := seedMissingCookiesToCDP(ctx, proc.cdp, snap.cookie); err != nil {
			slog.Warn("browser keeper seed cookies warning", "account_id", accountDBID, "err", err)
		}
	}

	if err := navigateAndWait(ctx, proc.cdp, defaultGoofishIMURL, 15*time.Second); err != nil {
		res.Message = "打开闲鱼页面失败: " + err.Error()
		return res
	}

	// Wait for Goofish Passport/Havana/MTOP JS to finish background cookie rotation.
	if !sleepContext(ctx, bk.refreshWait) {
		res.Message = "浏览器续期已取消或超时"
		return res
	}

	return bk.harvestAndPersistRefreshLocked(ctx, store, proc.cdp, accountDBID, profileDir, snap, start)
}

func (bk *BrowserKeeper) refreshFromLiveSessionLocked(
	ctx context.Context,
	store *db.Store,
	sess *interactiveSession,
	snap accountDBSnapshot,
	start time.Time,
) *BrowserRefreshResult {
	res := &BrowserRefreshResult{AccountID: sess.accountID}
	defer func() { res.DurationMs = time.Since(start).Milliseconds() }()

	curURL, title := getPageLocationAndTitle(ctx, sess.proc.cdp)
	res.CurrentURL = curURL
	cookieHeader, cookieMap, count, err := harvestCDPCookies(ctx, sess.proc.cdp)
	if err != nil {
		res.Message = "读取交互式浏览器 Cookie 失败: " + err.Error()
		return res
	}
	res.CookiesCount = count
	res.RiskBlocked = isRiskBlockedPage(curURL, title)
	res.LoggedIn = isLoggedInState(cookieMap, curURL, title)

	if !res.LoggedIn {
		res.Message = "交互式浏览器会话运行中（尚未完成登录），已跳过后台唤醒"
		return res
	}

	rotated := cookiesDiffer(snap.cookie, cookieMap)
	if err := persistBrowserCookies(ctx, store, sess.accountID, cookieHeader, rotated); err != nil {
		res.Message = "保存浏览器 Cookie 失败: " + err.Error()
		return res
	}
	bk.writeLastRefreshMarker(sess.profileDir)
	res.Success = true
	res.CookieRotated = rotated
	if rotated {
		res.Message = "已从当前交互式浏览器同步最新 Cookie"
	} else {
		res.Message = "交互式浏览器会话在线，Cookie 保持有效"
	}
	return res
}

func (bk *BrowserKeeper) harvestAndPersistRefreshLocked(
	ctx context.Context,
	store *db.Store,
	cdp *cdpClient,
	accountDBID int64,
	profileDir string,
	snap accountDBSnapshot,
	start time.Time,
) *BrowserRefreshResult {
	res := &BrowserRefreshResult{AccountID: accountDBID}
	defer func() { res.DurationMs = time.Since(start).Milliseconds() }()

	curURL, title := getPageLocationAndTitle(ctx, cdp)
	res.CurrentURL = curURL

	cookieHeader, cookieMap, count, err := harvestCDPCookies(ctx, cdp)
	if err != nil {
		res.Message = "提取浏览器 Cookie 失败: " + err.Error()
		return res
	}
	res.CookiesCount = count
	res.RiskBlocked = isRiskBlockedPage(curURL, title)
	res.LoggedIn = isLoggedInState(cookieMap, curURL, title)

	if res.RiskBlocked {
		res.Message = "触发闲鱼风控或滑块验证，请打开「长效托管登录 / 过滑块」手动完成验证"
		return res
	}
	if !res.LoggedIn {
		res.Message = "浏览器会话未登录或已跳转登录页，请打开「长效托管登录 / 过滑块」重新扫码"
		return res
	}

	rotated := cookiesDiffer(snap.cookie, cookieMap)
	if err := persistBrowserCookies(ctx, store, accountDBID, cookieHeader, rotated); err != nil {
		res.Message = "保存浏览器 Cookie 到数据库失败: " + err.Error()
		return res
	}
	bk.writeLastRefreshMarker(profileDir)

	res.Success = true
	res.CookieRotated = rotated
	if rotated {
		res.Message = fmt.Sprintf("托管浏览器续期成功，已刷新并持久化 %d 项 Cookie", count)
	} else {
		res.Message = fmt.Sprintf("托管浏览器巡检成功，会话在线（共 %d 项 Cookie）", count)
	}
	return res
}

// StartInteractive launches (or reuses) a persistent interactive headless browser session
// for QR login or Alibaba slider verification.
func (bk *BrowserKeeper) StartInteractive(ctx context.Context, store *db.Store, accountDBID int64, startURL string) (*BrowserInteractiveState, error) {
	if bk == nil || !bk.Available() {
		errMsg := "托管浏览器不可用"
		if bk != nil && bk.initErr != "" {
			errMsg = bk.initErr
		}
		return nil, errors.New(errMsg)
	}
	if accountDBID <= 0 {
		return nil, errors.New("无效的账号 ID")
	}

	targetURL := strings.TrimSpace(startURL)
	explicitURL := targetURL != ""
	if targetURL == "" {
		targetURL = defaultGoofishIMURL
	} else {
		validated, err := validateAllowedBrowserURL(targetURL)
		if err != nil {
			return nil, err
		}
		targetURL = validated
	}

	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	snap, snapErr := loadAccountSnapshot(ctx, store, accountDBID)
	if snapErr != nil {
		return nil, snapErr
	}

	bk.mu.Lock()
	sess := bk.sessions[accountDBID]
	bk.mu.Unlock()

	if sess != nil && sess.proc != nil && !sess.proc.isDead() {
		sess.touch()
		if explicitURL {
			if err := navigateAndWait(ctx, sess.proc.cdp, targetURL, 10*time.Second); err != nil {
				return nil, fmt.Errorf("跳转目标页失败: %w", err)
			}
			_ = sleepContext(ctx, 400*time.Millisecond)
		}
		return bk.captureStateLocked(ctx, store, sess, false)
	}
	if sess != nil {
		bk.mu.Lock()
		delete(bk.sessions, accountDBID)
		bk.mu.Unlock()
		if sess.proc != nil {
			sess.proc.close()
		}
	}

	profileDir := bk.accountProfileDir(accountDBID)
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建浏览器配置目录失败: %w", err)
	}
	removeStaleProfileLocks(profileDir)

	proc, err := bk.launchWithSlot(ctx, accountDBID, profileDir)
	if err != nil {
		return nil, fmt.Errorf("启动托管浏览器失败: %w", err)
	}

	if err := initStealthPage(ctx, proc.cdp); err != nil {
		proc.close()
		return nil, fmt.Errorf("初始化浏览器页面失败: %w", err)
	}

	if strings.TrimSpace(snap.cookie) != "" {
		if seedErr := seedMissingCookiesToCDP(ctx, proc.cdp, snap.cookie); seedErr != nil {
			slog.Warn("interactive browser seed cookies warning", "account_id", accountDBID, "err", seedErr)
		}
	}

	if err := navigateAndWait(ctx, proc.cdp, targetURL, 12*time.Second); err != nil {
		proc.close()
		return nil, fmt.Errorf("打开页面失败: %w", err)
	}
	_ = sleepContext(ctx, 600*time.Millisecond)

	now := time.Now()
	newSess := &interactiveSession{
		accountID:  accountDBID,
		profileDir: profileDir,
		proc:       proc,
		createdAt:  now,
	}
	newSess.touch()
	bk.mu.Lock()
	if bk.closed {
		bk.mu.Unlock()
		proc.close()
		return nil, errors.New("托管浏览器服务已关闭")
	}
	bk.sessions[accountDBID] = newSess
	bk.mu.Unlock()

	return bk.captureStateLocked(ctx, store, newSess, false)
}

// CaptureInteractive captures the current screenshot & login state of an active interactive session,
// automatically persisting cookies when login completes on www.goofish.com.
func (bk *BrowserKeeper) CaptureInteractive(ctx context.Context, store *db.Store, accountDBID int64) (*BrowserInteractiveState, error) {
	if bk == nil || !bk.Available() {
		return nil, errors.New("托管浏览器不可用")
	}
	if accountDBID <= 0 {
		return nil, errors.New("无效的账号 ID")
	}

	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	bk.mu.Lock()
	sess := bk.sessions[accountDBID]
	bk.mu.Unlock()

	if sess == nil || sess.proc == nil || sess.proc.isDead() {
		if sess != nil {
			bk.mu.Lock()
			if bk.sessions[accountDBID] == sess {
				delete(bk.sessions, accountDBID)
			}
			bk.mu.Unlock()
			if sess.proc != nil {
				sess.proc.close()
			}
		}
		return &BrowserInteractiveState{
			Active:    false,
			AccountID: accountDBID,
			ViewportW: browserViewportW,
			ViewportH: browserViewportH,
			Message:   "浏览器会话未启动或已超时关闭",
		}, nil
	}

	sess.touch()
	return bk.captureStateLocked(ctx, store, sess, false)
}

// PerformInteractiveAction dispatches a user action (click, drag, type, key, navigate, reload, sync)
// to the active interactive browser session and returns the updated state.
func (bk *BrowserKeeper) PerformInteractiveAction(ctx context.Context, store *db.Store, accountDBID int64, act BrowserAction) (*BrowserInteractiveState, error) {
	if bk == nil || !bk.Available() {
		return nil, errors.New("托管浏览器不可用")
	}
	if accountDBID <= 0 {
		return nil, errors.New("无效的账号 ID")
	}

	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	bk.mu.Lock()
	sess := bk.sessions[accountDBID]
	bk.mu.Unlock()

	if sess == nil || sess.proc == nil || sess.proc.isDead() {
		return nil, errors.New("当前没有活跃的浏览器会话，请先启动会话")
	}
	sess.touch()
	cdp := sess.proc.cdp

	actType := strings.ToLower(strings.TrimSpace(act.Type))
	switch actType {
	case "click":
		x := clampBrowserCoord(act.X, 0, float64(browserViewportW))
		y := clampBrowserCoord(act.Y, 0, float64(browserViewportH))
		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseMoved", "x": x, "y": y,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送鼠标移动失败: %w", err)
		}
		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送鼠标按下失败: %w", err)
		}
		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送鼠标释放失败: %w", err)
		}
		_ = sleepContext(ctx, bk.actionDelay)
		return bk.captureStateLocked(ctx, store, sess, false)

	case "drag":
		x1 := clampBrowserCoord(act.X, 0, float64(browserViewportW))
		y1 := clampBrowserCoord(act.Y, 0, float64(browserViewportH))
		x2 := clampBrowserCoord(act.ToX, 0, float64(browserViewportW))
		y2 := clampBrowserCoord(act.ToY, 0, float64(browserViewportH))

		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseMoved", "x": x1, "y": y1,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送拖拽起始移动失败: %w", err)
		}
		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mousePressed", "x": x1, "y": y1, "button": "left", "clickCount": 1, "buttons": 1,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送拖拽按下失败: %w", err)
		}

		const steps = 14
		stepDelay := bk.actionDelay / 10
		if stepDelay > 22*time.Millisecond {
			stepDelay = 22 * time.Millisecond
		}
		for i := 1; i <= steps; i++ {
			t := float64(i) / float64(steps)
			// Smooth quadratic ease-out curve for Alibaba slider captchas.
			eased := 1.0 - (1.0-t)*(1.0-t)
			curX := x1 + (x2-x1)*eased
			// Tiny organic vertical arc (<= 1.2px) in mid-drag, settling back to exact y2 at end.
			yJitter := math.Sin(t*math.Pi) * 1.2
			curY := clampBrowserCoord(y1+(y2-y1)*eased+yJitter, 0, float64(browserViewportH))
			if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
				"type": "mouseMoved", "x": curX, "y": curY, "button": "left", "buttons": 1,
			}, nil); err != nil {
				return nil, fmt.Errorf("发送拖拽轨迹失败: %w", err)
			}
			if stepDelay > 0 && !sleepContext(ctx, stepDelay) {
				return nil, ctx.Err()
			}
		}

		if err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseReleased", "x": x2, "y": y2, "button": "left", "clickCount": 1, "buttons": 0,
		}, nil); err != nil {
			return nil, fmt.Errorf("发送拖拽释放失败: %w", err)
		}
		_ = sleepContext(ctx, bk.actionDelay*2)
		return bk.captureStateLocked(ctx, store, sess, false)

	case "type":
		if act.Text != "" {
			if err := cdp.call(ctx, "Input.insertText", map[string]any{
				"text": act.Text,
			}, nil); err != nil {
				return nil, fmt.Errorf("输入文本失败: %w", err)
			}
			_ = sleepContext(ctx, bk.actionDelay)
		}
		return bk.captureStateLocked(ctx, store, sess, false)

	case "key":
		key := strings.TrimSpace(act.Key)
		if key == "" {
			return nil, errors.New("缺少按键参数 key")
		}
		kdParams, kuParams := buildCDPKeyEventParams(key)
		if err := cdp.call(ctx, "Input.dispatchKeyEvent", kdParams, nil); err != nil {
			return nil, fmt.Errorf("发送按键按下失败: %w", err)
		}
		if err := cdp.call(ctx, "Input.dispatchKeyEvent", kuParams, nil); err != nil {
			return nil, fmt.Errorf("发送按键释放失败: %w", err)
		}
		_ = sleepContext(ctx, bk.actionDelay)
		return bk.captureStateLocked(ctx, store, sess, false)

	case "navigate":
		targetURL, err := validateAllowedBrowserURL(act.URL)
		if err != nil {
			return nil, err
		}
		if err := navigateAndWait(ctx, cdp, targetURL, 10*time.Second); err != nil {
			return nil, fmt.Errorf("页面跳转失败: %w", err)
		}
		_ = sleepContext(ctx, bk.actionDelay*2)
		return bk.captureStateLocked(ctx, store, sess, false)

	case "reload":
		if err := reloadAndWait(ctx, cdp, 10*time.Second); err != nil {
			return nil, fmt.Errorf("刷新页面失败: %w", err)
		}
		_ = sleepContext(ctx, bk.actionDelay*2)
		return bk.captureStateLocked(ctx, store, sess, false)

	case "sync":
		return bk.captureStateLocked(ctx, store, sess, true)

	default:
		return nil, fmt.Errorf("不支持的浏览器操作类型: %s", act.Type)
	}
}

// SyncInteractiveCookies immediately harvests cookies from the active interactive session
// and persists them into SQLite.
func (bk *BrowserKeeper) SyncInteractiveCookies(ctx context.Context, store *db.Store, accountDBID int64) (*BrowserInteractiveState, error) {
	if bk == nil || !bk.Available() {
		return nil, errors.New("托管浏览器不可用")
	}
	if accountDBID <= 0 {
		return nil, errors.New("无效的账号 ID")
	}

	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	bk.mu.Lock()
	sess := bk.sessions[accountDBID]
	bk.mu.Unlock()

	if sess == nil || sess.proc == nil || sess.proc.isDead() {
		return nil, errors.New("当前没有活跃的浏览器会话，请先启动会话")
	}
	sess.touch()
	return bk.captureStateLocked(ctx, store, sess, true)
}

// StopInteractive terminates the active interactive Chromium session for accountDBID
// and releases its resources and process group cleanly.
func (bk *BrowserKeeper) StopInteractive(accountDBID int64) {
	if bk == nil || accountDBID <= 0 {
		return
	}
	acctMu := bk.getAccountLock(accountDBID)
	acctMu.Lock()
	defer acctMu.Unlock()

	bk.mu.Lock()
	sess := bk.sessions[accountDBID]
	delete(bk.sessions, accountDBID)
	bk.mu.Unlock()

	if sess != nil && sess.proc != nil {
		sess.proc.close()
	}
}

func (bk *BrowserKeeper) captureStateLocked(
	ctx context.Context,
	store *db.Store,
	sess *interactiveSession,
	forceSync bool,
) (*BrowserInteractiveState, error) {
	cdp := sess.proc.cdp
	curURL, title := getPageLocationAndTitle(ctx, cdp)

	var shotRes struct {
		Data string `json:"data"`
	}
	if err := cdp.call(ctx, "Page.captureScreenshot", map[string]any{
		"format": "png",
	}, &shotRes); err != nil {
		return nil, fmt.Errorf("截取浏览器画面失败: %w", err)
	}

	cookieHeader, cookieMap, count, cookieErr := harvestCDPCookies(ctx, cdp)
	if cookieErr != nil {
		slog.Warn("capture interactive harvest cookies warning", "account_id", sess.accountID, "err", cookieErr)
	}

	snap, _ := loadAccountSnapshot(ctx, store, sess.accountID)
	hasAuthCookies := hasRequiredAuthCookies(cookieMap)
	riskBlocked := isRiskBlockedPage(curURL, title)
	loggedIn := isLoggedInState(cookieMap, curURL, title)

	synced := false
	msg := ""
	if forceSync {
		if !hasAuthCookies {
			msg = "当前尚未检测到已登录的闲鱼 Cookie（缺少 unb 或 cookie2），请先完成扫码或验证"
		} else {
			rotated := cookiesDiffer(snap.cookie, cookieMap)
			if err := persistBrowserCookies(ctx, store, sess.accountID, cookieHeader, rotated); err != nil {
				return nil, fmt.Errorf("同步浏览器 Cookie 失败: %w", err)
			}
			bk.writeLastRefreshMarker(sess.profileDir)
			sess.everSynced = true
			synced = true
			loggedIn = true
			msg = fmt.Sprintf("已立即同步 %d 项 Cookie 并保存 30 天浏览器托管环境", count)
		}
	} else if loggedIn && isOnGoofishHost(curURL) {
		needAutoSync := cookiesDiffer(snap.cookie, cookieMap) ||
			(store != nil && store.DB != nil && !strings.EqualFold(strings.TrimSpace(snap.cookieStatus), "valid")) ||
			!bk.HasProfile(sess.accountID)
		if needAutoSync {
			rotated := cookiesDiffer(snap.cookie, cookieMap)
			if err := persistBrowserCookies(ctx, store, sess.accountID, cookieHeader, rotated); err != nil {
				slog.Warn("interactive auto-sync persist cookies failed", "account_id", sess.accountID, "err", err)
			} else {
				bk.writeLastRefreshMarker(sess.profileDir)
				sess.everSynced = true
				synced = true
				msg = fmt.Sprintf("已自动同步 %d 项 Cookie 并保存持久化浏览器会话", count)
			}
		} else {
			msg = "已登录闲鱼，持久化浏览器会话运行正常"
		}
	} else if riskBlocked {
		msg = "检测到闲鱼安全验证/滑块，请在画面中拖动滑块完成验证"
	} else {
		msg = "请在浏览器画面中扫码登录或完成验证"
	}

	remSec := int(time.Until(sess.lastUsed().Add(bk.idleTimeout)).Seconds())
	if remSec < 0 {
		remSec = 0
	}

	acctKey := firstNonEmpty(cookieMap["unb"], cookieMap["munb"], snap.accountKey)
	nick := firstNonEmpty(
		snap.nickname,
		decodeCookieNick(cookieMap["tracknick"]),
		decodeCookieNick(cookieMap["_nk_"]),
		decodeCookieNick(cookieMap["dnk"]),
		decodeCookieNick(cookieMap["lgc"]),
	)

	return &BrowserInteractiveState{
		Active:        true,
		AccountID:     sess.accountID,
		ViewportW:     browserViewportW,
		ViewportH:     browserViewportH,
		CurrentURL:    curURL,
		Title:         title,
		LoggedIn:      loggedIn,
		Synced:        synced,
		AccountKey:    acctKey,
		Nickname:      nick,
		CookiesCount:  count,
		ScreenshotB64: shotRes.Data,
		Message:       msg,
		ExpiresInSec:  remSec,
	}, nil
}

// =============================================================================
// URL Validation (SSRF Protection), Login/Risk Detection & Cookie Persistence
// =============================================================================

// validateAllowedBrowserURL enforces strict https:// allowlist for goofish.com, taobao.com, and alicdn.com.
func validateAllowedBrowserURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("目标 URL 不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("无效的 URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("仅允许访问 https:// 协议的闲鱼/淘宝页面")
	}
	if u.User != nil {
		return "", errors.New("URL 不允许包含认证信息")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || net.ParseIP(host) != nil {
		return "", errors.New("URL 主机名无效")
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", errors.New("URL 仅允许默认 HTTPS 端口")
	}
	allowed := []string{"goofish.com", "taobao.com", "alicdn.com"}
	permitted := false
	for _, dom := range allowed {
		if host == dom || strings.HasSuffix(host, "."+dom) {
			permitted = true
			break
		}
	}
	if !permitted {
		return "", fmt.Errorf("禁止访问非白名单域名: %s（仅允许 goofish.com / taobao.com / alicdn.com）", host)
	}
	return u.String(), nil
}

func hasRequiredAuthCookies(cookieMap map[string]string) bool {
	if len(cookieMap) == 0 {
		return false
	}
	uid := firstNonEmpty(strings.TrimSpace(cookieMap["unb"]), strings.TrimSpace(cookieMap["munb"]))
	c2 := strings.TrimSpace(cookieMap["cookie2"])
	return uid != "" && c2 != ""
}

func isOnGoofishHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "www.goofish.com" || host == "goofish.com" || host == "h5.m.goofish.com"
}

func isRiskBlockedPage(rawURL, title string) bool {
	combined := strings.ToLower(rawURL + " " + title)
	markers := []string{
		"punish", "rgv587", "sec.taobao.com", "baxia", "captcha",
		"x5secdata", "slide", "滑块", "人机验证", "安全验证", "验证一下", "哎哟喂",
	}
	for _, m := range markers {
		if strings.Contains(combined, m) {
			return true
		}
	}
	return false
}

func isLoginPage(rawURL, title string) bool {
	lowerURL := strings.ToLower(strings.TrimSpace(rawURL))
	urlMarkers := []string{
		"passport.goofish.com",
		"login.taobao.com",
		"login.m.taobao.com",
		"mini_login",
		"/login",
		"qrcode",
	}
	for _, m := range urlMarkers {
		if strings.Contains(lowerURL, m) {
			return true
		}
	}
	lowerTitle := strings.ToLower(strings.TrimSpace(title))
	if strings.Contains(lowerTitle, "登录") && !strings.Contains(lowerTitle, "已登录") {
		return true
	}
	return false
}

func isLoggedInState(cookieMap map[string]string, curURL, title string) bool {
	if !hasRequiredAuthCookies(cookieMap) {
		return false
	}
	if isRiskBlockedPage(curURL, title) || isLoginPage(curURL, title) {
		return false
	}
	return true
}

func cookiesDiffer(existingCookieStr string, harvested map[string]string) bool {
	if len(harvested) == 0 {
		return false
	}
	existing, err := ParseCookie(existingCookieStr)
	if err != nil || len(existing) == 0 {
		return true
	}
	for k, v := range harvested {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if existing[k] != v {
			return true
		}
	}
	return false
}

func persistBrowserCookies(ctx context.Context, store *db.Store, accountDBID int64, cookieHeader string, rotated bool) error {
	if store == nil || store.DB == nil || accountDBID <= 0 || strings.TrimSpace(cookieHeader) == "" {
		return nil
	}
	if err := UpdateAccountCookiesByDBID(ctx, store, accountDBID, cookieHeader); err != nil {
		return err
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	if rotated {
		_, err := store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET cookie_status = 'valid', keepalive_status = 'ok', keepalive_error = '', last_error = '',
			    last_keepalive_at = ?, session_refreshed_at = ?, updated_at = ?
			WHERE id = ?
		`, nowStr, nowStr, nowStr, accountDBID)
		return err
	}
	_, err := store.DB.ExecContext(ctx, `
		UPDATE accounts
		SET cookie_status = 'valid', keepalive_status = 'ok', keepalive_error = '', last_error = '',
		    last_keepalive_at = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, nowStr, accountDBID)
	return err
}

// =============================================================================
// CDP Cookie Seeding, Harvesting & Page Control Helpers
// =============================================================================

type cdpCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
}

func fetchAllCDPCookies(ctx context.Context, cdp *cdpClient) ([]cdpCookie, error) {
	var res struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	err := cdp.call(ctx, "Storage.getCookies", nil, &res)
	if err != nil {
		if fbErr := cdp.call(ctx, "Network.getAllCookies", nil, &res); fbErr != nil {
			return nil, err
		}
	}
	return res.Cookies, nil
}

// mergeCDPCookies filters CDP cookies to goofish.com / idlefish.com / taobao.com using
// goofishDomainPriority (goofish.com > idlefish.com > taobao.com) and skips expired entries.
func mergeCDPCookies(raw []cdpCookie, nowUnix int64) (string, map[string]string, int) {
	cookieVals := make(map[string]string)
	cookiePrio := make(map[string]int)
	for _, c := range raw {
		k := strings.TrimSpace(c.Name)
		v := strings.TrimSpace(c.Value)
		if k == "" || v == "" {
			continue
		}
		// Session cookies report expires <= 0; only skip positively-set timestamps in the past.
		if c.Expires > 0 && int64(c.Expires) < nowUnix {
			continue
		}
		prio, _ := goofishDomainPriority(c.Domain)
		if prio == 0 {
			continue
		}
		if prevPrio, exists := cookiePrio[k]; !exists || prio >= prevPrio {
			cookieVals[k] = v
			cookiePrio[k] = prio
		}
	}
	if len(cookieVals) == 0 {
		return "", cookieVals, 0
	}
	return MergeCookieString("", cookieVals), cookieVals, len(cookieVals)
}

func harvestCDPCookies(ctx context.Context, cdp *cdpClient) (string, map[string]string, int, error) {
	raw, err := fetchAllCDPCookies(ctx, cdp)
	if err != nil {
		return "", nil, 0, err
	}
	header, m, count := mergeCDPCookies(raw, time.Now().Unix())
	return header, m, count, nil
}

// seedMissingCookiesToCDP seeds non-empty DB cookies into .goofish.com (and shared auth keys
// into .taobao.com) ONLY for keys that are missing from the persistent Chromium profile, so a
// fresher cookie2 already held in the persistent profile is never clobbered.
func seedMissingCookiesToCDP(ctx context.Context, cdp *cdpClient, dbCookieStr string) error {
	dbCookies := parseNonEmptyCookieUpdates(dbCookieStr)
	if len(dbCookies) == 0 {
		return nil
	}

	existingGoofish := make(map[string]bool)
	existingTaobao := make(map[string]bool)
	nowUnix := time.Now().Unix()

	if profileCookies, err := fetchAllCDPCookies(ctx, cdp); err == nil {
		for _, c := range profileCookies {
			k := strings.TrimSpace(c.Name)
			v := strings.TrimSpace(c.Value)
			if k == "" || v == "" {
				continue
			}
			if c.Expires > 0 && int64(c.Expires) < nowUnix {
				continue
			}
			prio, _ := goofishDomainPriority(c.Domain)
			if prio == 3 {
				existingGoofish[k] = true
			} else if prio == 1 {
				existingTaobao[k] = true
			}
		}
	}

	expires := float64(time.Now().Add(90 * 24 * time.Hour).Unix())
	keys := make([]string, 0, len(dbCookies))
	for k := range dbCookies {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var toSet []map[string]any
	for _, k := range keys {
		v := dbCookies[k]
		if !existingGoofish[k] {
			toSet = append(toSet, map[string]any{
				"name":    k,
				"value":   v,
				"domain":  ".goofish.com",
				"path":    "/",
				"expires": expires,
			})
		}
		if taobaoSharedCookieKeys[k] && !existingTaobao[k] {
			toSet = append(toSet, map[string]any{
				"name":    k,
				"value":   v,
				"domain":  ".taobao.com",
				"path":    "/",
				"expires": expires,
			})
		}
	}
	if len(toSet) == 0 {
		return nil
	}
	return cdp.call(ctx, "Network.setCookies", map[string]any{"cookies": toSet}, nil)
}

func initStealthPage(ctx context.Context, cdp *cdpClient) error {
	_ = cdp.call(ctx, "Page.enable", nil, nil)
	_ = cdp.call(ctx, "Network.enable", nil, nil)
	_ = cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             browserViewportW,
		"height":            browserViewportH,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, nil)
	_ = cdp.call(ctx, "Network.setUserAgentOverride", map[string]any{
		"userAgent":      DefaultUserAgent,
		"acceptLanguage": "zh-CN,zh;q=0.9,en;q=0.8",
	}, nil)
	const stealthJS = `(() => {
  try {
    Object.defineProperty(navigator, 'webdriver', { get: () => undefined, configurable: true });
    if (!window.chrome) { window.chrome = { runtime: {} }; }
    else if (!window.chrome.runtime) { window.chrome.runtime = {}; }
    Object.defineProperty(navigator, 'languages', { get: () => ['zh-CN', 'zh', 'en'], configurable: true });
  } catch (e) {}
})();`
	return cdp.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": stealthJS,
	}, nil)
}

func navigateAndWait(ctx context.Context, cdp *cdpClient, targetURL string, loadTimeout time.Duration) error {
	cdp.drainLoadEvents()
	if err := cdp.call(ctx, "Page.navigate", map[string]any{"url": targetURL}, nil); err != nil {
		return err
	}
	cdp.waitForLoad(ctx, loadTimeout)
	return nil
}

func reloadAndWait(ctx context.Context, cdp *cdpClient, loadTimeout time.Duration) error {
	cdp.drainLoadEvents()
	if err := cdp.call(ctx, "Page.reload", map[string]any{"ignoreCache": false}, nil); err != nil {
		return err
	}
	cdp.waitForLoad(ctx, loadTimeout)
	return nil
}

func getPageLocationAndTitle(ctx context.Context, cdp *cdpClient) (string, string) {
	var evalRes struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	err := cdp.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    `JSON.stringify({url: String(location.href || ''), title: String(document.title || '')})`,
		"returnByValue": true,
	}, &evalRes)
	if err == nil && evalRes.Result.Value != "" {
		var meta struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if json.Unmarshal([]byte(evalRes.Result.Value), &meta) == nil {
			return meta.URL, meta.Title
		}
	}

	var histRes struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"entries"`
	}
	if err := cdp.call(ctx, "Page.getNavigationHistory", nil, &histRes); err == nil {
		if histRes.CurrentIndex >= 0 && histRes.CurrentIndex < len(histRes.Entries) {
			e := histRes.Entries[histRes.CurrentIndex]
			return e.URL, e.Title
		}
	}
	return "", ""
}

func buildCDPKeyEventParams(key string) (keyDown map[string]any, keyUp map[string]any) {
	code := key
	vk := 0
	text := ""

	switch key {
	case "Enter":
		code = "Enter"
		vk = 13
		text = "\r"
	case "Backspace":
		code = "Backspace"
		vk = 8
	case "Tab":
		code = "Tab"
		vk = 9
	case "Escape":
		code = "Escape"
		vk = 27
	case "Delete":
		code = "Delete"
		vk = 46
	case "Space", " ":
		key = " "
		code = "Space"
		vk = 32
		text = " "
	case "ArrowLeft":
		code = "ArrowLeft"
		vk = 37
	case "ArrowUp":
		code = "ArrowUp"
		vk = 38
	case "ArrowRight":
		code = "ArrowRight"
		vk = 39
	case "ArrowDown":
		code = "ArrowDown"
		vk = 40
	default:
		runes := []rune(key)
		if len(runes) == 1 {
			text = key
			vk = int(runes[0])
		}
	}

	keyDown = map[string]any{
		"type": "keyDown",
		"key":  key,
		"code": code,
	}
	keyUp = map[string]any{
		"type": "keyUp",
		"key":  key,
		"code": code,
	}
	if vk > 0 {
		keyDown["windowsVirtualKeyCode"] = vk
		keyUp["windowsVirtualKeyCode"] = vk
	}
	if text != "" {
		keyDown["text"] = text
	}
	return keyDown, keyUp
}

func clampBrowserCoord(v, minV, maxV float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return minV
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func removeStaleProfileLocks(profileDir string) {
	for _, name := range []string{"SingletonLock", "SingletonSocket", "SingletonCookie"} {
		_ = os.Remove(filepath.Join(profileDir, name))
	}
}

// =============================================================================
// Chromium Process Launcher & Process-Group Lifecycle
// =============================================================================

type browserProcess struct {
	cdp      *cdpClient
	cmd      *exec.Cmd
	waitDone chan struct{}
	exitErr  atomic.Pointer[error]
	closeFn  func()
	closed   atomic.Bool
}

func (p *browserProcess) isDead() bool {
	if p == nil || p.closed.Load() {
		return true
	}
	if p.cdp != nil && p.cdp.isClosed() {
		return true
	}
	if p.waitDone != nil {
		select {
		case <-p.waitDone:
			return true
		default:
		}
	}
	return false
}

func (bk *BrowserKeeper) acquireBrowserSlot(ctx context.Context) (func(), error) {
	if bk == nil || bk.sem == nil {
		return func() {}, nil
	}
	select {
	case bk.sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-bk.sem
			})
		}, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("等待可用浏览器并发槽位超时(上限 %d): %w", bk.maxConcurrent, ctx.Err())
	}
}

func (bk *BrowserKeeper) launchWithSlot(ctx context.Context, accountDBID int64, profileDir string) (*browserProcess, error) {
	release, err := bk.acquireBrowserSlot(ctx)
	if err != nil {
		return nil, err
	}
	proc, err := bk.launchFn(ctx, accountDBID, profileDir)
	if err != nil {
		release()
		return nil, err
	}
	if proc == nil {
		release()
		return nil, errors.New("browser launcher returned nil process")
	}
	prevClose := proc.closeFn
	proc.closeFn = func() {
		if prevClose != nil {
			prevClose()
		}
		release()
	}
	return proc, nil
}

func (p *browserProcess) close() {
	if p == nil || !p.closed.CompareAndSwap(false, true) {
		return
	}
	if p.closeFn != nil {
		defer p.closeFn()
	}

	// Ask Chromium to exit gracefully first so its SQLite Cookies DB flushes to user-data-dir.
	if p.cdp != nil {
		if p.cmd != nil {
			graceCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			_ = p.cdp.call(graceCtx, "Browser.close", nil, nil)
			cancel()
		}
		p.cdp.close()
	}

	if p.cmd == nil || p.cmd.Process == nil {
		return
	}

	pid := p.cmd.Process.Pid
	hasPgid := p.cmd.SysProcAttr != nil && p.cmd.SysProcAttr.Setpgid
	if hasPgid && pid > 0 {
		defer func() {
			// Non-blocking fallback cleanup of the entire process group (-pid) to catch
			// any orphaned renderer/zygote children even after the main process exits.
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}()
	}

	if p.waitWithTimeout(1500 * time.Millisecond) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if p.waitWithTimeout(1000 * time.Millisecond) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = p.waitWithTimeout(2000 * time.Millisecond)
}

func (p *browserProcess) waitWithTimeout(d time.Duration) bool {
	if p.waitDone == nil {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.waitDone:
		return true
	case <-t.C:
		return false
	}
}

type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func allocateFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (bk *BrowserKeeper) launchChromium(ctx context.Context, _ int64, profileDir string) (*browserProcess, error) {
	port, err := allocateFreeLoopbackPort()
	if err != nil {
		return nil, fmt.Errorf("分配调试端口失败: %w", err)
	}

	args := []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--disable-gpu",
		"--disable-blink-features=AutomationControlled",
		fmt.Sprintf("--window-size=%d,%d", browserViewportW, browserViewportH),
		"--lang=zh-CN",
		"--user-agent=" + DefaultUserAgent,
		"--user-data-dir=" + profileDir,
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=" + strconv.Itoa(port),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-extensions",
		"--mute-audio",
		"--password-store=basic",
		"--use-mock-keychain",
		"about:blank",
	}

	cmd := exec.Command(bk.browserBin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderrBuf := &cappedBuffer{max: 8192}
	cmd.Stdout = io.Discard
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("exec chromium failed: %w", err)
	}

	waitDone := make(chan struct{})
	proc := &browserProcess{
		cmd:      cmd,
		waitDone: waitDone,
	}
	go func() {
		wErr := cmd.Wait()
		if wErr != nil {
			proc.exitErr.Store(&wErr)
		}
		close(waitDone)
	}()

	wsURL, err := waitForCDPPageTarget(ctx, port, proc)
	if err != nil {
		proc.close()
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			return nil, fmt.Errorf("%w (stderr: %s)", err, truncateRunes(detail, 300))
		}
		return nil, err
	}

	cdp, err := dialCDP(ctx, wsURL)
	if err != nil {
		proc.close()
		return nil, fmt.Errorf("连接 Chromium CDP WebSocket 失败: %w", err)
	}
	proc.cdp = cdp
	return proc, nil
}

func waitForCDPPageTarget(ctx context.Context, port int, proc *browserProcess) (string, error) {
	deadline := time.Now().Add(15 * time.Second)
	listURL := fmt.Sprintf("http://127.0.0.1:%d/json/list", port)
	newURL := fmt.Sprintf("http://127.0.0.1:%d/json/new?about:blank", port)

	type cdpTarget struct {
		Type                 string `json:"type"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}

	for attempt := 0; time.Now().Before(deadline); attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		select {
		case <-proc.waitDone:
			var waitErr error
			if ep := proc.exitErr.Load(); ep != nil {
				waitErr = *ep
			}
			return "", fmt.Errorf("Chromium 进程启动后立即退出: %v", waitErr)
		default:
		}

		reqCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, listURL, nil)
		resp, err := directLoopbackHTTPClient.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			cancel()

			if resp.StatusCode == http.StatusOK {
				var targets []cdpTarget
				if json.Unmarshal(body, &targets) == nil {
					for _, t := range targets {
						if t.Type == "page" && strings.TrimSpace(t.WebSocketDebuggerURL) != "" {
							return strings.TrimSpace(t.WebSocketDebuggerURL), nil
						}
					}
					// If DevTools is up with 0 page targets, create one.
					if attempt >= 2 {
						if created := createCDPBlankTarget(ctx, newURL); created != "" {
							return created, nil
						}
					}
				}
			}
		} else {
			cancel()
		}

		if !sleepContext(ctx, 150*time.Millisecond) {
			return "", ctx.Err()
		}
	}
	return "", fmt.Errorf("等待 Chromium DevTools 端口 %d 就绪超时", port)
}

func createCDPBlankTarget(ctx context.Context, newURL string) string {
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, method, newURL, nil)
		if err != nil {
			cancel()
			continue
		}
		resp, err := directLoopbackHTTPClient.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		_ = resp.Body.Close()
		cancel()
		if resp.StatusCode == http.StatusOK {
			var t struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			if json.Unmarshal(body, &t) == nil && strings.TrimSpace(t.WebSocketDebuggerURL) != "" {
				return strings.TrimSpace(t.WebSocketDebuggerURL)
			}
		}
	}
	return ""
}

// =============================================================================
// Minimal Pure-Go Chrome DevTools Protocol (CDP) WebSocket Client
// =============================================================================

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("CDP error %d: %s", e.Code, e.Message)
}

type cdpResponse struct {
	ID     *int64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *cdpError       `json:"error,omitempty"`
}

type cdpClient struct {
	conn       *websocket.Conn
	readCancel context.CancelFunc
	writeMu    sync.Mutex
	nextID     atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan cdpResponse

	loadCh  chan struct{}
	doneCh  chan struct{}
	closeMu sync.Mutex
	closed  bool
	readErr error
}

func dialCDP(ctx context.Context, wsURL string) (*cdpClient, error) {
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: directLoopbackHTTPClient,
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(cdpMaxReadBytes)

	readCtx, readCancel := context.WithCancel(context.Background())
	c := &cdpClient{
		conn:       conn,
		readCancel: readCancel,
		pending:    make(map[int64]chan cdpResponse),
		loadCh:     make(chan struct{}, 4),
		doneCh:     make(chan struct{}),
	}
	go c.readLoop(readCtx)
	return c, nil
}

func (c *cdpClient) readLoop(ctx context.Context) {
	defer func() {
		c.closeMu.Lock()
		c.closed = true
		c.closeMu.Unlock()
		close(c.doneCh)
	}()

	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.closeMu.Lock()
			c.readErr = err
			c.closeMu.Unlock()
			return
		}
		var msg cdpResponse
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID != nil {
			c.pendingMu.Lock()
			ch, ok := c.pending[*msg.ID]
			if ok {
				delete(c.pending, *msg.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				select {
				case ch <- msg:
				default:
				}
			}
			continue
		}
		if msg.Method == "Page.loadEventFired" {
			select {
			case c.loadCh <- struct{}{}:
			default:
			}
		}
	}
}

func (c *cdpClient) isClosed() bool {
	if c == nil {
		return true
	}
	select {
	case <-c.doneCh:
		return true
	default:
		return false
	}
}

func (c *cdpClient) close() {
	if c == nil {
		return
	}
	c.readCancel()
	c.closeMu.Lock()
	already := c.closed
	c.closed = true
	c.closeMu.Unlock()
	if !already {
		_ = c.conn.Close(websocket.StatusNormalClosure, "bye")
	}
	<-c.doneCh
}

func (c *cdpClient) drainLoadEvents() {
	for {
		select {
		case <-c.loadCh:
		default:
			return
		}
	}
}

func (c *cdpClient) waitForLoad(ctx context.Context, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-c.loadCh:
	case <-c.doneCh:
	case <-ctx.Done():
	case <-t.C:
	}
}

func (c *cdpClient) call(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.isClosed() {
		return errors.New("CDP 连接已关闭")
	}

	id := c.nextID.Add(1)
	req := map[string]any{
		"id":     id,
		"method": method,
	}
	if params != nil {
		req["params"] = params
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}

	respCh := make(chan cdpResponse, 1)
	c.pendingMu.Lock()
	if c.isClosed() {
		c.pendingMu.Unlock()
		return errors.New("CDP 连接已关闭")
	}
	c.pending[id] = respCh
	c.pendingMu.Unlock()

	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}()

	c.writeMu.Lock()
	writeErr := c.conn.Write(ctx, websocket.MessageText, payload)
	c.writeMu.Unlock()
	if writeErr != nil {
		return writeErr
	}

	select {
	case resp := <-respCh:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode CDP %s result: %w", method, err)
			}
		}
		return nil
	case <-c.doneCh:
		c.closeMu.Lock()
		rErr := c.readErr
		c.closeMu.Unlock()
		if rErr != nil {
			return fmt.Errorf("CDP 连接中断: %w", rErr)
		}
		return errors.New("CDP 连接已关闭")
	case <-ctx.Done():
		return ctx.Err()
	}
}
