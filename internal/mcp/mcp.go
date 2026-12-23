package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const DefaultMCPVersion = "2025-03-26"

var supportedMCPVersions = map[string]bool{
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
}

// HandlerOptions configures optional dependencies for the MCP Handler.
type HandlerOptions struct {
	FulfillSvc   *fulfillment.Service
	ConnMgr      *xianyu.ConnectionManager
	RiskGuard    *xianyu.RiskGuard
	Watchdog     *watchdog.Watchdog
	NotifySvc    *notify.Service
	SupplierOpts []suppliers.BuildOption
}

// Handler implements the Streamable HTTP MCP endpoint (`/mcp`).
type Handler struct {
	Cfg          *config.Settings
	Store        *db.Store
	FulfillSvc   *fulfillment.Service
	ConnMgr      *xianyu.ConnectionManager
	RiskGuard    *xianyu.RiskGuard
	Watchdog     *watchdog.Watchdog
	NotifySvc    *notify.Service
	SupplierOpts []suppliers.BuildOption
	RateLimiter  *MCPRateLimiter
}

// NewHandler builds an intranet-only, Bearer-authenticated http.Handler for `/mcp`.
func NewHandler(
	cfg *config.Settings,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	connMgr *xianyu.ConnectionManager,
	riskGuard *xianyu.RiskGuard,
) http.Handler {
	return NewHandlerWithOptions(cfg, store, &HandlerOptions{
		FulfillSvc: fulfillSvc,
		ConnMgr:    connMgr,
		RiskGuard:  riskGuard,
	})
}

// NewHandlerWithOptions builds an intranet-only, Bearer-authenticated http.Handler for `/mcp`
// with full P1 control-plane dependencies.
func NewHandlerWithOptions(cfg *config.Settings, store *db.Store, opts *HandlerOptions) http.Handler {
	h := &Handler{
		Cfg:         cfg,
		Store:       store,
		RateLimiter: NewMCPRateLimiter(DefaultMCPGlobalRateLimit, DefaultMCPHighImpactRateLimit, DefaultMCPRateWindow),
	}
	if opts != nil {
		h.FulfillSvc = opts.FulfillSvc
		h.ConnMgr = opts.ConnMgr
		h.RiskGuard = opts.RiskGuard
		h.Watchdog = opts.Watchdog
		h.NotifySvc = opts.NotifySvc
		h.SupplierOpts = opts.SupplierOpts
	}
	return RequireIntranet(cfg)(security.RequireBearer(store, cfg)(h))
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		h.handlePost(w, r)
	case http.MethodGet:
		h.handleGet(w, r)
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request) {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, ": xyhub mcp streamable-http ready\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":              true,
		"service":         "xyhub",
		"transport":       "streamable-http",
		"protocolVersion": DefaultMCPVersion,
		"tools_count":     len(ToolDefinitions()),
	})
}

func (h *Handler) handlePost(w http.ResponseWriter, r *http.Request) {
	const maxMCPBodyBytes = 4 * 1024 * 1024
	if r.ContentLength > maxMCPBodyBytes {
		writeRPCJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32600, "message": "Request body too large"},
		}, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMCPBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		status := http.StatusBadRequest
		msg := "Parse error"
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
			msg = "Request body too large"
		}
		writeRPCJSON(w, status, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32700, "message": msg},
		}, nil)
		return
	}

	var payload any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32700, "message": "Parse error"},
		}, nil)
		return
	}

	extraHeaders := map[string]string{}
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		extraHeaders["Mcp-Session-Id"] = sid
	}
	_, clientIP := ResolveClientIP(r, h.Cfg)

	if batch, isBatch := payload.([]any); isBatch {
		if len(batch) == 0 {
			writeRPCJSON(w, http.StatusBadRequest, map[string]any{
				"jsonrpc": "2.0",
				"id":      nil,
				"error":   map[string]any{"code": -32600, "message": "Empty batch"},
			}, extraHeaders)
			return
		}
		responses := make([]map[string]any, 0, len(batch))
		for _, item := range batch {
			if msg, ok := item.(map[string]any); ok {
				if resp := h.handleRPCMessage(r.Context(), clientIP, msg, extraHeaders); resp != nil {
					responses = append(responses, resp)
				}
			}
		}
		if len(responses) == 0 {
			for k, v := range extraHeaders {
				w.Header().Set(k, v)
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeRPCJSON(w, http.StatusOK, responses, extraHeaders)
		return
	}

	msg, ok := payload.(map[string]any)
	if !ok {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32600, "message": "Invalid Request"},
		}, extraHeaders)
		return
	}

	resp := h.handleRPCMessage(r.Context(), clientIP, msg, extraHeaders)
	if resp == nil {
		for k, v := range extraHeaders {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPCJSON(w, http.StatusOK, resp, extraHeaders)
}

func (h *Handler) handleRPCMessage(ctx context.Context, clientIP string, msg map[string]any, extraHeaders map[string]string) map[string]any {
	method, _ := msg["method"].(string)
	reqID, hasID := msg["id"]
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	// JSON-RPC Notification (no id)
	if !hasID || method == "notifications/initialized" {
		return nil
	}

	switch method {
	case "initialize":
		clientVer, _ := params["protocolVersion"].(string)
		negotiated := DefaultMCPVersion
		if supportedMCPVersions[clientVer] {
			negotiated = clientVer
		}
		if extraHeaders["Mcp-Session-Id"] == "" {
			extraHeaders["Mcp-Session-Id"] = strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"result": map[string]any{
				"protocolVersion": negotiated,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "xyhub", "version": "2.1.0"},
				"instructions":    "xyhub 多渠道虚拟商品与闲鱼个人经营台 MCP 服务。查询、合规扫描、利润分析、会话读取、草稿和卡密入库可直接执行；发布新品、编辑商品、自动扩品/巡检、手动发货和发买家消息默认 dry_run=true 试运行预览。",
			},
		}

	case "ping":
		return map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{}}

	case "tools/list":
		return map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"tools": ToolDefinitions()}}

	case "resources/list":
		return map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"resources": []any{}}}

	case "prompts/list":
		return map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"prompts": []any{}}}

	case "tools/call":
		toolName, _ := params["name"].(string)
		toolArgs, _ := params["arguments"].(map[string]any)
		if toolArgs == nil {
			toolArgs = map[string]any{}
		}
		if h.RateLimiter != nil && !h.RateLimiter.Allow(clientIP, toolName, toolArgs) {
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      reqID,
				"error":   map[string]any{"code": MCPRateLimitErrorCode, "message": MCPRateLimitErrorMessage},
			}
		}
		if !isKnownTool(toolName) {
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      reqID,
				"error":   map[string]any{"code": -32602, "message": "Unknown tool: " + toolName},
			}
		}
		data, err := h.dispatchTool(ctx, toolName, toolArgs)
		if err != nil {
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      reqID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "操作未成功：" + err.Error()}},
					"isError": true,
				},
			}
		}
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"result": map[string]any{
				"content":           []map[string]any{{"type": "text", "text": string(pretty)}},
				"structuredContent": data,
				"isError":           false,
			},
		}

	default:
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"error":   map[string]any{"code": -32601, "message": "Method not found: " + method},
		}
	}
}

func writeRPCJSON(w http.ResponseWriter, status int, body any, headers map[string]string) {
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
