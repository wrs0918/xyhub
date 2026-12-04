# REST API, MCP & Generic Webhook Supplier Reference

## 1. Authentication & Base URLs

- **Local Dev URL**: `http://127.0.0.1:8080`
- **Remote / Container URL**: Set `XYHUB_URL` or `XIANYU_URL` (e.g. `http://your-server:8080`)
- **AI / CLI / MCP Auth**: Stateless HTTP header `Authorization: Bearer <API_TOKEN>` (bypasses browser CSRF cookie requirement).
- **MCP Endpoint**: `POST /mcp` (Streamable HTTP JSON-RPC 2.0: `initialize`, `notifications/initialized`, `ping`, `tools/list`, `tools/call`).

---

## 2. Built-in Generic Supplier System (`delivery_mode = "supplier"`) & Custom Webhook (`delivery_mode = "webhook"`)

`xianyu_reseller` natively integrates upstream HTTP suppliers without any sidecar bridge container:
- **`Supplier` entity (`/api/suppliers`)**: Stores `adapter` (`generic_http`), `base_url`, `api_key` (write-only; responses only expose `has_key: boolean`), and `config` JSON (sensitive headers masked as `"***"`).
- **Safety & Money Guards**:
  - Live product/price/stock lookup before purchase (**fail-closed** on lookup error, 404, or out-of-stock).
  - Cost-inversion circuit breaker (`margin_guard=true`, `min_profit_cny`, `max_cost_cny`).
  - Upstream idempotency (`Idempotency-Key: xy-{order_no}`) + local `Fulfillment` deduplication (`upstream_order_id` persisted; pending upstream orders are recovered via `lookup_order` rather than re-purchased).
  - Zero-spend dry-run via `POST /api/products/{id}/test-delivery` and `POST /api/orders/{id}/fulfill` (`{"dry_run": true}`).

Custom external webhooks (`delivery_mode = "webhook"`) are also supported via the standard HTTP Webhook contract:

### Outbound Request Sent by `xianyu_reseller`
- **Method & URL**: `POST` (or `GET`) to `product.webhook_url`
- **Headers**:
  - `Content-Type: application/json`
  - `Idempotency-Key: xy-{order_no}` (guarantees zero double-spend on retries)
  - Merged custom headers from `product.webhook_headers` (e.g., `{"Authorization": "Bearer ..."}`)
- **Default JSON Body** (or rendered `webhook_body_template`):
  ```json
  {
    "order_id": "284910293847102",
    "account_id": "2210987654321",
    "buyer_id": "2201234567890",
    "item_id": "891234567890",
    "sku_key": "ext-sku",
    "quantity": 1,
    "amount_cny": 29.9
  }
  ```

### Expected Supplier Response
- **HTTP 200 OK**:
  ```json
  {
    "ok": true,
    "content": "Account: xxx\nCode: yyy",
    "external_order_id": "ord_123456",
    "cached": false
  }
  ```
  `xianyu_reseller` extracts `webhook_response_field` (dot-path supported, e.g. `content` or `data.card`), renders `delivery_template` if configured, sends the message to the buyer via `XianyuLive.send_text`, and calls `mtop.taobao.idle.logistic.consign.dummy` to confirm virtual shipment.
- **Partial Failure Recovery (`webhook_pending`)**:
  If the upstream webhook succeeded (returned `content`) but Xianyu chat delivery failed transiently, `Fulfillment` stores `delivered_content` so `orders fulfill <id> --force-retry` re-sends the cached content **without** re-purchasing upstream.

---

## 3. REST Endpoint Quick Map

| Domain | Endpoints |
|---|---|
| **Health & Settings** | `GET /api/health`, `GET /api/dashboard`, `GET /api/settings`, `PATCH /api/settings`, `POST /api/settings/test-notify`, `GET /api/audit-logs` |
| **Accounts & QR** | `GET /api/accounts`, `POST /api/accounts`, `PATCH /api/accounts/{id}`, `PUT /api/accounts/{id}/cookie`, `DELETE /api/accounts/{id}`, `POST /api/accounts/{id}/verify`, `POST /api/accounts/qr/start`, `GET /api/accounts/qr/{session_id}/poll` |
| **Items** | `GET /api/items`, `POST /api/accounts/{id}/items/sync`, `POST /api/items/{item_id}/shelve`, `POST /api/items/{item_id}/unshelve`, `PATCH /api/items/{item_id}` (`dry_run`), `POST /api/items/{item_id}/polish`, `POST /api/items/{item_id}/bind`, `DELETE /api/items/{item_id}` |
| **Publish & Market** | `POST /api/media/upload` (multipart `file`), `GET /api/xianyu/categories`, `GET /api/xianyu/addresses`, `POST /api/ai/generate`, `POST /api/market/search`, `GET /api/listings`, `POST /api/listings`, `PATCH /api/listings/{id}`, `DELETE /api/listings/{id}`, `POST /api/listings/{id}/approve`, `POST /api/listings/{id}/publish` (`dry_run`) |
| **Suppliers** | `GET /api/supplier-adapters`, `GET /api/suppliers`, `GET /api/suppliers/{id}`, `POST /api/suppliers`, `PATCH /api/suppliers/{id}`, `DELETE /api/suppliers/{id}`, `POST /api/suppliers/{id}/test` (read-only), `GET /api/suppliers/{id}/catalog` |
| **Products & Stock** | `GET /api/products`, `POST /api/products`, `PATCH /api/products/{id}`, `DELETE /api/products/{id}`, `POST /api/products/{id}/test-delivery` (zero-spend dry-run), `POST /api/products/{id}/test-webhook`, `GET /api/inventory`, `POST /api/inventory`, `DELETE /api/inventory/{id}` |
| **Orders, Chat & Rules** | `GET /api/orders`, `POST /api/orders/sync`, `POST /api/orders/{id}/fulfill` (`dry_run`, `force_retry`), `POST /api/orders/{id}/ship` (`dry_run`), `GET /api/messages`, `POST /api/messages/send` (`dry_run`), `GET /api/rules`, `POST /api/rules`, `PATCH /api/rules/{id}`, `DELETE /api/rules/{id}` |

---

## 4. Common Troubleshooting

- **`HTTP 401 / 403`**: Verify `XIANYU_API_TOKEN` (or `API_TOKEN` in `.env`) matches the active token shown in Web UI **设置 -> AI 控制连接** (`GET /api/settings`).
- **`RGV587` / `FAIL_SYS_USER_VALIDATE`**: Xianyu anti-bot risk control triggered. Pause automated mutations for 30–60 minutes; avoid burst price edits or rapid republishing.
- **`SESSION_EXPIRED`**: Run `xyctl.py accounts qr-start` + `qr-poll` or `xyctl.py accounts update-cookie <id> --cookie-file ...`, then verify with `xyctl.py accounts verify <id>`.
