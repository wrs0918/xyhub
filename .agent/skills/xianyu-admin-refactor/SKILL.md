---
name: xianyu-admin-refactor
description: >-
  Authoritative refactoring, reliability, and seller-operations specification for
  xyhub (Go 1.26 + SQLite backend & React 19 + TypeScript + Tailwind v4 + shadcn/ui
  admin console). Defines mandatory schemas, state machines, error taxonomies,
  operation log contracts, and frontend primitives for composite order+SKU idempotency,
  2-phase stock lock/commit/rollback, zero silent errors, full-link order logs,
  3-color status tokens, abnormal-first order sorting, OrderDrawer timeline,
  flight-locked buttons, batch card paste deduplication, and cursor-aware template
  variable insertion with live preview.
---

# xyhub Refactoring & Fulfillment Reliability Specification (`xianyu-admin-refactor`)

Authoritative architecture and code-audit standard for `/Users/gongweihuashui/Home/xianyu_reseller`.
Every audit finding and refactoring step across Go (`cmd/`, `internal/`) and React (`web/src/`) MUST conform to this specification alongside:
- `.agent/skills/golang-database/SKILL.md` (SQLite transactions, parameterized SQL, row closing, context propagation)
- `.agent/skills/golang-error-handling/SKILL.md` (Go 1.26 error wrapping, zero `_ =` silent swallowing, typed `errors.AsType` / `errors.As`, `slog`)
- `.agent/skills/vercel-react-best-practices/SKILL.md` (React async waterfall elimination, `useDeferredValue`, memoization, client query dedup)
- `.agent/skills/vercel-composition-patterns/SKILL.md` (React 19 compound components, ref-as-prop, avoiding boolean prop explosion)
- `.agent/skills/web-design-guidelines/SKILL.md` & `.agents/skills/foolproof-ux/SKILL.md` (WCAG AA contrast, plain-Chinese single-mode UX, mobile `390×844` responsiveness)

---

## Priority Classification Rubric (P0 / P1 / P2)

All audit findings and staged implementation plans MUST be strictly ordered by:

- **P0 — 防重发 / 防漏发 / 防吞卡 / 防静默丢单（高危资金与履约安全隐患）**
  - Duplicate card/upstream purchase or duplicate IM send races (`order_no + sku_key` idempotency gaps, missing frontend synchronous flight-locks on mutation buttons).
  - 1-step premature `consumed_at` stock deduction without 2-phase `locked -> consumed / rollback` or unsafe rollback when `msg_sent == 1`.
  - Silent error discards (`_, _ =`, `_ =`) on DB state transitions, MTOP/LWP delivery paths, cookie/keepalive writes, or dropped failure notifications.
  - Template placeholder typos / missing `{{content}}` or missing backend `{{buyer_nick}}` substitution causing blank/broken buyer deliveries.
- **P1 — 高频运营排障与日常提效（秒级定位异常、少点少错）**
  - Structured `ErrorCategory` + `error_code` + `retryable` persisted in SQLite and surfaced with 1-click fix CTAs.
  - Append-only `order_operation_logs` table + `GET /api/orders/{id}/logs` + visual full-link timeline inside `<OrderDrawer>`.
  - Front-loaded Order Status Tabs + `abnormal-first` priority sorting (pinning `failed`, `delivery_pending`, `refunding`, and overdue `paid` orders to the top).
  - Real-time client-side card batch paste analyzer & deduplicator (`<StockPasteAnalyzer>`) + dry-run DB conflict check before import.
  - Cursor-aware template variable chips (`selectionStart`/`selectionEnd`) + real-time buyer IM bubble preview (`<TemplateVariableEditor>`).
  - Universal 1-click `<CopyableText>` / `<CopyButton>` across all IDs and card deliverables.
- **P2 — 视觉体系、基础组件抽离与工程规范统一**
  - Unified 3+1 traffic-light status tokens (`success` 正常绿 / `warning` 待处理黄 / `danger` 异常红 / `neutral` 中性灰) & `<StatusBadge>`, eliminating ad-hoc hardcoded Tailwind color classes across pages.
  - React 19 composition cleanup (replacing `forwardRef`, boolean prop proliferation, and monolithic 1,000+ LOC page components with focused sub-components) and Go repository/service boundary hygiene.

---

## Part I — Backend Engineering & Workflow Guardrails (`internal/`)

### B1. 订单号 + SKU 幂等锁防重发 (Composite `order_no + sku_key` Idempotency)

#### Current Codebase Smells to Audit & Eliminate
1. **`order_id`-only Locking & Constraint**:
   - `fulfillments` (`internal/db/migrations.go`) currently keys on `order_id INTEGER NOT NULL UNIQUE`.
   - `Service.acquireOrderLock(orderID int64)` and `workerQueued map[int64]struct{}` (`internal/fulfillment/service.go`) lock only by `orders.id`.
   - If `xianyu/im_ws.go` (`HandleLiveWSFrame`), `xianyu/orders.go` (`SyncAccountSellerOrders`), `internal/db/dedup_orders.go` (19-digit float64-rounded twin merge), or `internal/channels/` (`inbound.go`, `sellauth.go`, `digiseller.go`) race across two `orders` rows or replay webhooks, `orderID`-only memory locks do not serialize across canonical `(order_no, sku_key)`.
2. **Sub-Slot Multi-Quantity Idempotency**:
   - `sub_deliveries_json` checkpoints upstream purchases inside a JSON blob on `fulfillments`, lacking a normalized relational `UNIQUE(order_no, sku_key, slot_index)` guard across local stock and upstream suppliers.

#### Mandatory Architecture & Schema Contract
1. **Canonical Key Construction**:
   - **JSON 19-Digit Precision Red Line**: Every JSON decode touching external payloads MUST use `dec := json.NewDecoder(...); dec.UseNumber()` — NEVER decode order/item/buyer IDs through `float64` / `map[string]any` without `UseNumber()`.
   - **`CanonicalOrderNo(channel, rawOrderNo string) string`**: Trims whitespace and prefixes non-Xianyu channel namespace consistently (e.g., `sellauth-<ext_id>`), rejecting empty `order_no`.
   - **`ResolveSKUKey(order *db.Order, product *db.Product, skuSpec string) string`**:
     - If `product != nil && strings.TrimSpace(product.SKUCode) != ""` -> `strings.TrimSpace(product.SKUCode)`.
     - Else if `strings.TrimSpace(skuSpec) != ""` -> `"spec:" + shortSHA256(order.ItemID + ":" + strings.ToLower(strings.TrimSpace(skuSpec)))`.
     - Else -> `"default"`.
   - **Composite Idempotency Key**: `idemKey := canonicalOrderNo + "::" + skuKey`.
2. **Two-Tier Locking (Memory + SQLite)**:
   - **Tier 1 (In-Process Ref-Counted Mutex)**: `acquireIdempotencyLock(idemKey string) func()` + `workerQueued map[string]struct{}` keyed by `idemKey` (`order_no::sku_key`), zero memory leak (auto-delete when `refs == 0`).
   - **Tier 2 (SQLite Unique Index & Sub-Slot Ledger)**:
     ```sql
     -- Idempotent migration on fulfillments:
     ALTER TABLE fulfillments ADD COLUMN order_no VARCHAR(128) NOT NULL DEFAULT '';
     ALTER TABLE fulfillments ADD COLUMN sku_key VARCHAR(128) NOT NULL DEFAULT 'default';
     CREATE UNIQUE INDEX IF NOT EXISTS uq_fulfillments_order_no_sku
       ON fulfillments (order_no, sku_key)
       WHERE order_no != '';

     -- Per-unit slot ledger preventing partial retry double-spend on qty > 1:
     CREATE TABLE IF NOT EXISTS fulfillment_slots (
       id INTEGER PRIMARY KEY AUTOINCREMENT,
       fulfillment_id INTEGER NOT NULL REFERENCES fulfillments(id) ON DELETE CASCADE,
       order_no VARCHAR(128) NOT NULL,
       sku_key VARCHAR(128) NOT NULL DEFAULT 'default',
       slot_index INTEGER NOT NULL DEFAULT 1,
       state VARCHAR(24) NOT NULL DEFAULT 'claimed', -- claimed | locked | delivered | rolled_back
       inventory_item_id INTEGER REFERENCES inventory_items(id) ON DELETE SET NULL,
       upstream_order_id VARCHAR(128) NOT NULL DEFAULT '',
       content_cipher_or_text TEXT NOT NULL DEFAULT '',
       cost_cny NUMERIC(12, 2),
       created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
       updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
       CONSTRAINT uq_fulfillment_slot UNIQUE (order_no, sku_key, slot_index)
     );
     ```

---

### B2. 卡密两阶段核销（锁定 -> 发货 -> 成功核销 / 失败回滚）

#### Current Codebase Smells to Audit & Eliminate
- `claimStockBatch` (`internal/fulfillment/service.go:995-1099`) currently executes `UPDATE inventory_items SET order_id = ?, order_no = ?, consumed_at = ? WHERE id = ? AND consumed_at IS NULL` **before** `SendMessage` or `ConfirmShipment` runs!
- There is no `locked` state, no `lock_expires_at`, and no deterministic `RollbackStockBatch` when an order is refunded/closed/unbound or fails permanently **before** `msg_sent = 1`.

#### Mandatory 2-Phase Inventory State Machine

```mermaid
stateDiagram-v2
    [*] --> available : Batch Import (unexpired)
    available --> expired : expires_at <= now
    available --> locked : Phase 1 LockStockBatch(order_no, sku_key, qty, ttl=15m)
    locked --> consumed : Phase 2A CommitStockBatch (IM sent & platform shipped)
    locked --> consumed : msg_sent == 1 (IRREVERSIBLE — plaintext already exposed to buyer!)
    locked --> available : Phase 2B RollbackStockBatch (ONLY when msg_sent == 0 AND terminal cancel/refund/manual release/verified orphan lease)
```

1. **Idempotent Schema Additions on `inventory_items`**:
   ```sql
   ALTER TABLE inventory_items ADD COLUMN status VARCHAR(20) NOT NULL DEFAULT 'available';
   ALTER TABLE inventory_items ADD COLUMN locked_order_id INTEGER REFERENCES orders(id) ON DELETE SET NULL;
   ALTER TABLE inventory_items ADD COLUMN locked_order_no VARCHAR(128) NOT NULL DEFAULT '';
   ALTER TABLE inventory_items ADD COLUMN locked_sku_key VARCHAR(128) NOT NULL DEFAULT '';
   ALTER TABLE inventory_items ADD COLUMN locked_at DATETIME;
   ALTER TABLE inventory_items ADD COLUMN lock_expires_at DATETIME;

   CREATE INDEX IF NOT EXISTS ix_inventory_items_avail_fifo
     ON inventory_items (product_id, status, expires_at, id);
   CREATE INDEX IF NOT EXISTS ix_inventory_items_lock_lookup
     ON inventory_items (locked_order_no, locked_sku_key, status);
   ```
   *(Backfill rule on startup: rows with `consumed_at IS NOT NULL` -> `status = 'consumed'`; rows with `consumed_at IS NULL` and `expires_at <= now` -> `status = 'expired'`; else `'available'`.)*

2. **Phase 1 — `LockStockBatch(ctx, productID, orderID, orderNo, skuKey, qty, leaseTTL)`**:
   - Runs inside a single `BEGIN IMMEDIATE` write transaction.
   - **Crash-Recovery Reuse**: Queries `inventory_items WHERE locked_order_no = ? AND locked_sku_key = ? AND status IN ('locked', 'consumed') ORDER BY id ASC`. Reuses already-locked items first; only locks `needed = qty - len(reused)`.
   - **All-or-Nothing FIFO Allocation**: Queries `status = 'available' AND consumed_at IS NULL AND StockUnexpiredCond ORDER BY id ASC LIMIT needed`. If `< needed`, rolls back transaction (0 new items locked!) and returns typed `STOCK_INSUFFICIENT`.
   - Sets `status = 'locked'`, `locked_order_id`, `locked_order_no`, `locked_sku_key`, `locked_at = now`, `lock_expires_at = now + 15m`, and writes `fulfillment_slots` + `STOCK_LOCKED` operation log.

3. **Phase 2A — `CommitStockBatch(ctx, orderID, orderNo, skuKey)`**:
   - Invoked immediately after delivery succeeds (`msg_sent == 1 && ship_confirmed == 1` for Xianyu; response persisted for direct non-Xianyu channels).
   - Atomically updates `status = 'consumed'`, `order_id = locked_order_id`, `order_no = locked_order_no`, `consumed_at = now`, `lock_expires_at = NULL`, and writes `STOCK_COMMITTED` operation log.

4. **Phase 2B — `RollbackStockBatch(ctx, orderID, orderNo, skuKey, reason)` & IRON RED LINE**:
   - **IRON RED LINE (严禁泄密卡回滚重卖)**:
     Before ANY rollback from `locked -> available`, the transaction MUST re-read `fulfillments.msg_sent` AND check `EXISTS(SELECT 1 FROM messages WHERE account_id = ? AND external_id = ?)` on the **writer** connection (`Store.DB`):
     - **If `msg_sent == 1` (card plaintext was already transmitted over IM)**: **NEVER roll back to `available`!** Instead, force-transition the item to `consumed` (bound to `order_no`) so a second buyer can NEVER receive an exposed card!
   - **Valid Rollback Triggers (strictly when `msg_sent == 0`)**:
     1. Order transitions to terminal non-deliverable status (`refunded`, `closed`, `cancelled`) prior to IM send.
     2. Admin clicks `"释放锁定卡密"` on a `failed` order (e.g., before switching product rules) while `msg_sent == 0`.
     3. Background lease sweeper reclaims orphaned `locked` rows (`lock_expires_at < now`) ONLY when in the same `BEGIN IMMEDIATE` transaction `fulfillments.msg_sent == 0` AND `fulfillments.status NOT IN ('processing', 'delivered', 'delivery_pending')`, simultaneously clearing `fulfillments.delivered_content = ''` and recording `STOCK_ROLLED_BACK`.

---

### B3. 消除静默异常并归类错误原因入库 (Zero Silent Errors & Structured Error Taxonomy)

#### Prohibited Go Anti-Patterns
1. **ZERO `_, _ =` or `_ =` on State-Mutating or External I/O Calls**:
   - Forbidden on `ExecContext`, `QueryRowContext(...).Scan(...)`, `tx.Commit()`, MTOP/LWP send & consign calls, cookie persistence, order/chat sync upserts, and webhook dispatches.
   - Allowed ONLY on `defer rows.Close()`, `defer tx.Rollback()` (after commit), and `http.Response.Body.Close()`.
2. **ZERO Bare `_ = recover()`**:
   - Any worker panic recovery MUST capture `r := recover()`, format `debug.Stack()`, log via `slog.Error("worker panic recovered", ...)`, mark the in-flight fulfillment `failed` with `INTERNAL_ERR`, and append an `order_operation_logs` entry.
3. **ZERO Silent Alert Drops**:
   - If `notifySem` is saturated, log `slog.Warn` and record the alert failure in `notification_logs` / `order_operation_logs` rather than silently discarding critical `fulfillment_failed` / `cookie_expired` events.

#### Canonical `ErrorCategory` Taxonomy & Persistence

Every fulfillment error MUST classify into a typed `*FulfillmentError` implementing `error` and persisted on `fulfillments`:

```sql
ALTER TABLE fulfillments ADD COLUMN error_category VARCHAR(32) NOT NULL DEFAULT '';
ALTER TABLE fulfillments ADD COLUMN error_code VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE fulfillments ADD COLUMN retryable BOOLEAN NOT NULL DEFAULT 0;
ALTER TABLE fulfillments ADD COLUMN failed_stage VARCHAR(32) NOT NULL DEFAULT '';
ALTER TABLE fulfillments ADD COLUMN retry_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE fulfillments ADD COLUMN last_error_at DATETIME;
```

| `ErrorCategory` | `retryable` | Typical Trigger | Plain-Chinese Seller Recovery Action |
|---|---|---|---|
| `AUTH_EXPIRED` | `false` | `FAIL_SYS_SESSION_EXPIRED`, Cookie invalid/missing, account offline | 去「闲鱼账号」扫码刷新登录，再点「立即补发」 |
| `RISK_RGV587` | `false` | `RGV587_ERROR`, `FAIL_SYS_USER_VALIDATE`, slider/captcha risk control | 触发闲鱼接口频控保护，等待冷却或刷新 Cookie 后补发 |
| `RULE_UNBOUND` | `false` | `product_id IS NULL`, inactive rule, unmatched `sku_spec`, automation switch off | 去「在售宝贝 / 自动发货」绑定有效规则后点「立即补发」 |
| `STOCK_INSUFFICIENT` | `false` | Available unexpired `inventory_items < quantity` | 去「卡密库存」补入新卡密后点「立即补发」 |
| `SUPPLIER_TIMEOUT` | `true` | Upstream HTTP timeout, 502/503/504, `pending_delivery` | 货源接口响应超时，系统自动退避重试或点「立即补发」 |
| `SUPPLIER_COST_INVERTED` | `false` | `margin_guard` cost > ceiling / profit < floor, or supplier insufficient balance | 触发防亏本熔断或货源余额不足，核查进货价/充值后补发 |
| `IM_DISCONNECTED` | `true` | Goofish LWP WebSocket disconnected / reconnecting / network timeout | 聊天通道重连中（卡密已锁定不重扣），自动恢复或点「立即补发」 |
| `IM_SEND_REJECTED` | `false` | Missing `conversation_id`, LWP business rejection, sensitive content block | 检查会话或发货话术敏感词，或复制卡密手动发给买家 |
| `CONSIGN_STATUS_MISMATCH` | `false` | MTOP virtual consign rejected (`trade_closed`, `refunding`, unpaid) | 订单处于退款/关闭/非待发货状态，核实闲鱼后台状态 |
| `DB_CONTENTION` | `true` | `SQLITE_BUSY`, optimistic CAS race | 数据库短暂繁忙，系统将自动安全重试 |
| `INTERNAL_ERR` | `false` | Empty rendered template, malformed webhook config, recovered panic | 检查发货规则配置与全链路日志详情 |

---

### B4. 记录订单全链路操作日志 (`order_operation_logs`)

`audit_logs` remains for global admin settings/login auditing. Per-order lifecycle observability MUST use an append-only `order_operation_logs` table:

```sql
CREATE TABLE IF NOT EXISTS order_operation_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  order_id INTEGER REFERENCES orders(id) ON DELETE CASCADE,
  order_no VARCHAR(128) NOT NULL,
  sku_key VARCHAR(128) NOT NULL DEFAULT 'default',
  event_type VARCHAR(40) NOT NULL,
  stage VARCHAR(32) NOT NULL,       -- sync | match | idempotency | stock | supplier | im | consign | post_sale
  actor VARCHAR(32) NOT NULL,       -- system_ws | scheduler | admin | webhook | watchdog
  status VARCHAR(16) NOT NULL,      -- ok | warn | error
  error_category VARCHAR(32) NOT NULL DEFAULT '',
  error_code VARCHAR(64) NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS ix_order_op_logs_order_id ON order_operation_logs (order_id, id ASC);
CREATE INDEX IF NOT EXISTS ix_order_op_logs_order_no ON order_operation_logs (order_no, id ASC);
```

- **14 Standardized `event_type`s**:
  `ORDER_SYNCED`, `SKU_MATCHED`, `IDEMPOTENCY_CLAIMED`, `STOCK_LOCKED`, `SUPPLIER_PURCHASED`, `IM_MSG_SENT`, `PLATFORM_SHIPPED`, `STOCK_COMMITTED`, `STOCK_ROLLED_BACK`, `FULFILL_FAILED`, `MANUAL_RETRY`, `NUDGE_SENT`, `AUTO_RATED`, `REFUND_ALERT`.
- **Redaction Rule**: `metadata_json` and `summary` MUST strip API keys, cookies, and raw card secrets (`security.Redact` + `maskCardContent`), recording item IDs (`inventory_item_ids: [41, 42]`) and masked previews (`"X9K****72P"`).
- **HTTP Contract**: `GET /api/orders/{id}/logs` returns `{ order_id, order_no, logs: OrderOperationLog[] }` in ascending chronological order (`id ASC`).
- **Template Parity Fix**: `RenderMultiDeliveryTemplate` (`internal/fulfillment/multi_spec.go`) MUST support `{{buyer_nick}}` and `{buyer_nick}` (falling back to `order.BuyerID` or `"亲"` when empty) to match frontend variable chips 1:1.

---

## Part II — Frontend & Seller Operations Efficiency (`web/src/`)

### F1. 抽离统一基础组件与三色状态色规范（正常绿 / 待处理黄 / 异常红）

#### Semantic 3+1 Traffic-Light Tokens (`web/src/lib/status-tokens.ts` + `<StatusBadge>`)
Replace scattered page-local badge functions and raw `bg-blue-500/*`, `bg-sky-500/*`, `bg-red-100`, `bg-emerald-500/*` classes with **4 strict semantic tones** passing WCAG AA (`>= 4.5:1`) in Light & Dark themes:

| Semantic Tone | Meaning | Visual Classes (Light & Dark) | Domain States Mapped |
|---|---|---|---|
| `success` (**正常绿**) | 正常 / 已完成 / 在线 | `bg-emerald-500/12 text-emerald-700 border-emerald-500/25 dark:bg-emerald-500/20 dark:text-emerald-300 dark:border-emerald-400/30` | `delivered`, `shipped`, `completed`, `online`, `cookie:valid`, `stock:available` |
| `warning` (**待处理黄**) | 待处理 / 锁定中 / 需关注 | `bg-amber-500/14 text-amber-800 border-amber-500/30 dark:bg-amber-500/20 dark:text-amber-300 dark:border-amber-400/30` | `pending_ship`, `delivery_pending`, `webhook_pending`, `processing`, `pending_rate`, `stock:locked`, `low_stock` |
| `danger` (**异常红**) | 失败 / 售后 / 掉线 / 断货 | `bg-rose-500/14 text-rose-700 border-rose-500/30 dark:bg-rose-500/22 dark:text-rose-300 dark:border-rose-400/30` | `failed`, `refund`, `refunding`, `cookie:expired`, `risk_blocked`, `zero_stock` |
| `neutral` (**中性灰**) | 未付款 / 已关闭 / 归档 | `bg-muted text-muted-foreground border-border` | `pending_pay`, `closed`, `disabled`, `history`, `stock:consumed`, `stock:expired` |

#### Shared Component Contracts (`web/src/components/common/`)
```tsx
// 1. Unified StatusBadge
export type StatusTone = 'success' | 'warning' | 'danger' | 'neutral'
export interface StatusBadgeProps {
  tone: StatusTone
  label: string
  dot?: boolean
  pulse?: boolean // true only for active P0 danger / delivery_pending attention states
  icon?: React.ReactNode
  className?: string
}

// 2. Unified CopyableText & CopyButton
export interface CopyableTextProps {
  value: string
  display?: string
  label?: string        // e.g. "订单号" -> toast "已复制订单号" & aria-label="复制订单号"
  mono?: boolean        // defaults true for IDs/codes (`font-mono tabular-nums`)
  truncateMaxWidth?: string
}

// 3. Synchronous Flight-Locked Action Button
export interface ActionLockButtonProps extends React.ComponentProps<typeof Button> {
  lockKey: string       // e.g. `fulfill:${order.id}` or `stock:import:${productId}`
  onAction: () => Promise<unknown>
  loadingText?: string  // e.g. "补发中…"
}
```

---

### F2. 订单状态 Tab 前置与异常置顶排序 (`OrdersPage.tsx`)

1. **Tab Placement**:
   - Render order status Tabs **immediately below `<PageHeader>` and above search/filter inputs**, with `flex-wrap h-auto` (zero horizontal scrollbar on `1440×900` and `390×844`).
   - Include live `tabular-nums` count badges on tabs; highlight `异常/待发货` count in `danger` tone when any `failed` / `delivery_pending` order exists, else `warning` tone when `> 0`.
2. **Abnormal-First Priority Comparator (`compareOrdersAbnormalFirst`)**:
   - In `all` and `pending_ship` tabs, NEVER sort purely by `created_at DESC` (which buries a 2-hour-old failed order beneath newer completed orders). Sort by `(priorityTier ASC, urgencyTimestamp ASC/DESC, id DESC)`:
     - **Tier 0 (`danger`)**: Active `fulfillment_status === 'failed'` (not closed/refunded).
     - **Tier 1 (`warning`)**: `fulfillment_status === 'delivery_pending' || 'webhook_pending'` (content locked, awaiting IM/consign retry).
     - **Tier 2 (`danger`)**: Active `refund` / `refunding` dispute orders.
     - **Tier 3 (`warning`)**: Paid unshipped orders (`pending_ship`, `fulfillment_status === 'pending'`), ordered with overdue (`paid_at` > 2 min ago) first.
     - **Tier 4 (`warning`)**: `fulfillment_status === 'processing'`.
     - **Tier 5 (`success`/`neutral`)**: Normal `shipped`, `pending_rate`, `completed`, `pending_pay`, `closed` ordered by `order_created_at DESC, id DESC`.
   - Rows in Tiers 0–2 render a subtle left status indicator (`border-l-3 border-l-rose-500` or `border-l-amber-500`) and inline 1-click recovery CTA.

---

### F3. 侧边抽屉查看订单详情与全链路日志 (`OrderDrawer.tsx`)

- `<OrderDrawer>` MUST work seamlessly from `OrdersPage`, `ChatPage`, and `DashboardPage` (`overscroll-behavior: contain`, preserving parent scroll and filter state).
- **Mandatory Sections**:
  1. **Order Snapshot & Profit Header**: `<StatusBadge>` pair (order status + fulfillment status), `<CopyableText>` for `order_no`, `buyer_id`, `platform_item_id`, `upstream_order_id`, plus `amount_cny`, `cost_cny`, and net profit (`tabular-nums`).
  2. **Structured Error Diagnosis Card**: Reads `error_category` + `error_code` + `retryable` (with fallback to `formatFulfillmentErrorPlain`) and renders a direct 1-click fix CTA (`去绑定规则` / `去补库存` / `去扫码重登` / `立即安全补发`).
  3. **Two-Phase Stock & Delivery Checkpoints**: Visual checklist showing `① 幂等锁抢占` -> `② 卡密锁定/货源取货 (locked/consumed)` -> `③ 闲鱼私信送达 (msg_sent)` -> `④ 平台虚拟发货 (ship_confirmed)`, masked/revealable delivered content with `<CopyButton>`, and `"释放锁定卡密"` button strictly gated on `stock_status === 'locked' && !msg_sent`.
  4. **Full-Link Operation Log Timeline**: Fetches `GET /api/orders/{id}/logs` via TanStack Query (`['order-logs', order.id]`), displaying chronological timeline nodes with `StatusTone` dot, plain-Chinese event title, timestamp (`HH:mm:ss`), `duration_ms` pill, `actor` badge (`聊天推送` / `定时巡检` / `手动操作` / `渠道回调`), and expandable redacted metadata.

---

### F4. 一键复制与防连点 Loading 锁

1. **1-Click Copy Everywhere**:
   - Audit and wrap all IDs/secrets (`order_no`, `buyer_id`, `platform_item_id`, `sku_code`, `upstream_order_id`, `delivered_content`, `relogin_url`, `redeem_code`) with `<CopyableText>` or `<CopyButton>`.
   - Always call `e.stopPropagation()` on copy clicks inside interactive table rows or cards; swap icon `<Copy>` -> `<Check>` for 1500ms.
2. **Synchronous Ref-Guarded Flight-Lock (`useActionLock`)**:
   - **Rule**: Relying solely on `useState(false)` or `mutation.isPending` leaves a 1-frame synchronous race window (< 30ms double-click / double-tap) and fails when a single `useMutation` instance serves multiple table rows without per-ID lock tracking.
   - `useActionLock()` MUST check and add `lockKey` inside a `useRef<Set<string>>()` synchronously at entry (`if (locksRef.current.has(key)) return`), mirror active keys into React state to render `disabled` + `<Loader2 className="animate-spin" />`, and delete `lockKey` in `finally`.
   - Apply `<ActionLockButton>` (or `useActionLock`) across ALL mutating triggers in `OrdersPage`, `OrderDrawer`, `ItemsPage`, `PublishPage`, `CardsPage`, `RulesTab`, `StockTab`, `SuppliersTab`, `ChatPage`, `AccountsPage`, and `SettingsPage`.

---

### F5. 卡密批量粘贴去重校验 (`StockTab.tsx` -> `<StockPasteAnalyzer>`)

Before clicking `"确认导入"` in `StockTab.tsx`, provide real-time pre-import validation (using `useDeferredValue(importText)` so pasting 5,000 lines never blocks typing):
1. **Live Breakdown Pills (`tabular-nums`)**:
   - `总粘贴行数` (raw line count)
   - `空行/首尾空格` (blank lines ignored + lines trimmed)
   - `粘贴内重复` (exact duplicate lines within textarea after `trim()`, listing sample duplicate line numbers)
   - `待入库净有效数` (unique non-empty lines)
2. **1-Click Client Dedup & Format Check**:
   - When `intraPasteDuplicates > 0 || blankLines > 0`, highlight a `"✨ 一键剔除重复与空行"` button that rewrites `importText` to deduplicated canonical lines cleanly.
   - Flag suspicious formatting anomalies (e.g., lines `< 3` chars, accidental comma/CSV header row `"card,password"`).
3. **Pre-Import Existing Stock Conflict Preview**:
   - Debounced check (or `"预检库存冲突"` dry-run via `POST /api/products/{id}/stock/import` with `dry_run: true` / `check-duplicates`) comparing SHA-256 hashes against existing unconsumed/consumed stock for `importProductId`, showing `"与现有可用库存重复 X 条（导入将自动跳过）"` + previewing `batch_tag` & `expires_at` BEFORE committing write.

---

### F6. 话术变量快捷插入与实时预览 (`<TemplateVariableEditor>`)

Extract a unified `<TemplateVariableEditor>` for `RulesTab.tsx` (`delivery_template`), `AutoReplyPage.tsx` (`reply_text`), and `SettingsPage.tsx` (`confirm_nudge_text`, `rate_default_text`):
1. **Cursor-Position Variable Chips (`selectionStart` / `selectionEnd`)**:
   - Render clickable variable pills (`min-h-9` touch-friendly `<button type="button">`):
     - Delivery context: `{{content}}` (发货卡密/内容), `{{order_no}}` (订单号), `{{product_name}}` (规则名称), `{{item_title}}` (宝贝标题), `{{buyer_nick}}` (买家昵称), `{{quantity}}` (购买数量), `{{sku_spec}}` (拍下规格).
     - Nudge / Rate / AutoReply context: subset of supported tokens for that template.
   - Clicking a chip MUST insert at `textareaRef.current.selectionStart`..`selectionEnd` (never blindly appending to the end when cursor is mid-sentence!), restore focus, and set `textarea.setSelectionRange(nextPos, nextPos)` inside `requestAnimationFrame`.
2. **Placeholder Lint & Typo Guard**:
   - Detect broken braces or unknown/misspelled variables (e.g., `{content`, `{{conent}}`, `{{orderNo}}`) and show an inline `warning` alert with 1-click fix.
   - When `delivery_mode !== 'text'` and no content token (`{{content}}` / `{{code}}` / `{{codes}}`) is present, display prominent warning + 1-click insert.
3. **Real-Time Buyer IM Chat Bubble Preview**:
   - Live side-by-side (desktop) / collapsible bottom card (mobile) rendering the exact buyer-facing Goofish IM message bubble on every keystroke using realistic mock data (`order_no: "5127635378241018940"`, `buyer_nick: "闲鱼买家小王"`, `item_title: "会员月卡自动秒发"`, sample card code), including a `单件 (×1) / 多件 (×2)` preview toggle mirroring `FormatDeliveredItems`.
