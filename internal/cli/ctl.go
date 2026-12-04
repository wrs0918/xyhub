package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func getEnvFirst(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

type client struct {
	baseURL string
	token   string
	httpCli *http.Client
}

func newClient() *client {
	base := getEnvFirst("XYHUB_URL", "XIANYU_URL")
	if base == "" {
		port := getEnvFirst("PORT")
		if port == "" {
			port = "8080"
		}
		base = "http://127.0.0.1:" + port
	}
	return &client{
		baseURL: strings.TrimRight(base, "/"),
		token:   getEnvFirst("XYHUB_API_TOKEN", "XIANYU_API_TOKEN", "API_TOKEN"),
		httpCli: &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *client) do(method, path string, body any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}

	var pretty bytes.Buffer
	if json.Indent(&pretty, data, "", "  ") == nil {
		fmt.Println(pretty.String())
	} else {
		fmt.Println(string(data))
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// Run executes `xyhub ctl [--url URL] [--token TOKEN] <cmd> [args...]`.
func Run(args []string) error {
	c := newClient()

	// Parse leading --url / --token flags (supports both `--flag val` and `--flag=val`)
	for len(args) > 0 {
		a := strings.TrimSpace(args[0])
		if a == "--url" && len(args) >= 2 {
			c.baseURL = strings.TrimRight(strings.TrimSpace(args[1]), "/")
			args = args[2:]
			continue
		}
		if strings.HasPrefix(a, "--url=") {
			c.baseURL = strings.TrimRight(strings.TrimSpace(strings.TrimPrefix(a, "--url=")), "/")
			args = args[1:]
			continue
		}
		if a == "--token" && len(args) >= 2 {
			c.token = strings.TrimSpace(args[1])
			args = args[2:]
			continue
		}
		if strings.HasPrefix(a, "--token=") {
			c.token = strings.TrimSpace(strings.TrimPrefix(a, "--token="))
			args = args[1:]
			continue
		}
		break
	}

	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printHelp()
		return nil
	}

	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch cmd {
	case "status", "health":
		return c.do(http.MethodGet, "/api/health", nil)
	case "dashboard":
		return c.do(http.MethodGet, "/api/dashboard", nil)
	case "accounts":
		return c.do(http.MethodGet, "/api/accounts", nil)
	case "items":
		return c.do(http.MethodGet, "/api/items", nil)
	case "cards", "listings":
		return c.do(http.MethodGet, "/api/listings", nil)
	case "products":
		return c.do(http.MethodGet, "/api/products", nil)
	case "suppliers":
		return c.do(http.MethodGet, "/api/suppliers", nil)
	case "stock", "inventory":
		q := ""
		if len(rest) > 0 {
			q = "?product_id=" + url.QueryEscape(rest[0])
		}
		return c.do(http.MethodGet, "/api/inventory"+q, nil)
	case "orders":
		if len(rest) >= 2 && rest[0] == "evidence" {
			return c.do(http.MethodGet, "/api/orders/"+url.PathEscape(rest[1])+"/evidence-pack", nil)
		}
		return c.do(http.MethodGet, "/api/orders", nil)
	case "channels":
		return c.do(http.MethodGet, "/api/channels", nil)
	case "redeem":
		if len(rest) >= 2 && rest[0] == "generate" {
			pid, _ := strconv.ParseInt(rest[1], 10, 64)
			cnt := 5
			if len(rest) >= 3 {
				if n, err := strconv.Atoi(rest[2]); err == nil && n > 0 {
					cnt = n
				}
			}
			return c.do(http.MethodPost, "/api/redeem-codes", map[string]any{
				"product_id": pid,
				"count":      cnt,
			})
		}
		return c.do(http.MethodGet, "/api/redeem-codes", nil)
	case "compliance":
		text := strings.Join(rest, " ")
		return c.do(http.MethodPost, "/api/compliance/scan", map[string]any{
			"title": text,
		})
	case "profit":
		days := "30"
		if len(rest) > 0 {
			days = rest[0]
		}
		return c.do(http.MethodGet, "/api/analytics/profit?days="+url.QueryEscape(days), nil)
	default:
		printHelp()
		return fmt.Errorf("unknown ctl command: %s", cmd)
	}
}

func printHelp() {
	fmt.Println(`xyhub ctl — native CLI for xyhub

Environment:
  XYHUB_URL / XIANYU_URL              Server URL (default: http://127.0.0.1:8080)
  XYHUB_API_TOKEN / XIANYU_API_TOKEN  Bearer API token

Commands:
  status        Health check (/api/health)
  dashboard     Global summary (/api/dashboard)
  accounts      List accounts
  items         List platform items
  cards         List listing presets & drafts
  products      List delivery products
  suppliers     List upstream suppliers
  stock [pid]   List card inventory
  orders        List orders (or: orders evidence <id>)
  channels      List multi-channel configs
  redeem        List redeem codes (or: redeem generate <product_id> [count])
  compliance    Scan text for compliance risks (compliance <title...>)
  profit [days] Show risk-adjusted profit analytics`)
}
