# Xianyu Ops — CLI Cheatsheet & MCP Tool Map

Detailed parameter reference for `scripts/xyctl.py` (Python 3 stdlib only, no `.venv` needed) and the built-in Streamable HTTP `/mcp` server (`xianyu-personal`).

## 1. Channel Selection

| Scenario | Preferred Channel | Reason |
|---|---|---|
| Local subscription Agents (**Gemini CLI, Claude Code, Codex, Antigravity**), shell scripts, binary uploads, card stock files | **`scripts/xyctl.py`** | Lowest token cost, zero LLM API key, direct multipart binary upload & `.txt` card import. |
| Interactive queries in **Antigravity** when terminal LAN sandbox blocks direct HTTP | **Native MCP (`xianyu-personal`)** | Runs inside Antigravity Language Server with native tool permissions. |

```bash
# Subscription Agent quickstart (prints copy-paste env & skill mount guide)
python3 scripts/xyctl.py setup-skill

# Optional: preview or safely merge Antigravity MCP config
python3 scripts/xyctl.py setup-mcp --nas --print
python3 scripts/xyctl.py setup-mcp --nas --token "$XIANYU_API_TOKEN" --apply-antigravity
```

---

## 2. Universal CLI Reference (`scripts/xyctl.py`)

Config resolution order:
- URL: `--url` / `--nas` > `XIANYU_URL` > `.env` > `http://127.0.0.1:8080`
- Token: `--token` > `XIANYU_API_TOKEN` / `API_TOKEN` > `.env`
- Append `--json` to any command for raw JSON output.

### System, Settings & Audit
```bash
python3 scripts/xyctl.py status
python3 scripts/xyctl.py dashboard
python3 scripts/xyctl.py settings get
python3 scripts/xyctl.py settings set --automation on --polish-hour 9
python3 scripts/xyctl.py settings test-notify --message "NAS 连通性测试"
python3 scripts/xyctl.py audit-logs --limit 30
```

### Multi-Account & QR Login
```bash
python3 scripts/xyctl.py accounts list
python3 scripts/xyctl.py accounts qr-start
python3 scripts/xyctl.py accounts qr-poll <session_id>
python3 scripts/xyctl.py accounts add --nickname "主号" --cookie-file ./cookie.txt
python3 scripts/xyctl.py accounts update-cookie 1 --cookie-file ./cookie.txt
python3 scripts/xyctl.py accounts verify 1
python3 scripts/xyctl.py accounts toggle 1 --enable --auto-reply on --auto-delivery on --auto-polish on
python3 scripts/xyctl.py accounts sync 1 --scope all --mode full
python3 scripts/xyctl.py accounts sync-status 1
```

### Product Cards (商品卡片 — 可选发货规则，可一键克隆上架复用)
```bash
python3 scripts/xyctl.py cards list
python3 scripts/xyctl.py cards create \
  --account-id 1 --title "商品标题30字以内" --desc "商品详情文案" --price 19.9 \
  --quantity 5 --category-id "50023904" --address "浙江/杭州/西湖区" \
  --image "/uploads/cover.png" [--product-id 2] [--video "/uploads/demo.mp4"]
python3 scripts/xyctl.py cards update <card_id> --price 15.9 --product-id 2
python3 scripts/xyctl.py cards delete <card_id>

# Tier 2: ALWAYS preview with --dry-run first!
python3 scripts/xyctl.py cards publish <card_id> --dry-run [--account-id 1]
python3 scripts/xyctl.py cards publish <card_id> [--account-id 1] [--allow-duplicate]
```

### Online/Offline Items (同步 / 上下架 / 改价 / 擦亮 / 绑定发货)
```bash
python3 scripts/xyctl.py items sync 1 --status all
python3 scripts/xyctl.py items list --account-id 1 --status online
python3 scripts/xyctl.py items shelve <item_id> --account-id 1
python3 scripts/xyctl.py items unshelve <item_id> --account-id 1
python3 scripts/xyctl.py items polish <item_id> --account-id 1
python3 scripts/xyctl.py items bind <item_id> --product-id 2
python3 scripts/xyctl.py items bind <item_id> --unbind

# Tier 2: ALWAYS preview live edits with --dry-run first!
python3 scripts/xyctl.py items edit <item_id> --price 19.9 --quantity 5 --dry-run
python3 scripts/xyctl.py items edit <item_id> --price 19.9 --quantity 5
```

### Media Upload, Market Pricing & Legacy Drafts (`publish`)
```bash
python3 scripts/xyctl.py publish market-search "商品关键词" --account-id 1
python3 scripts/xyctl.py publish categories
python3 scripts/xyctl.py publish addresses "杭州西湖" --account-id 1
python3 scripts/xyctl.py publish ai-copy "商品关键词" --notes "自动发货 秒发" --price 19.9

# Upload binary cover image(s) and optional MP4 main video directly from disk
python3 scripts/xyctl.py publish upload-media listing_images/cover.png --json
python3 scripts/xyctl.py publish upload-media demo.mp4 --json

# Legacy draft commands (still supported; prefer `cards` for reusable listings)
python3 scripts/xyctl.py publish draft-list
python3 scripts/xyctl.py publish draft-create --account-id 1 --title "..." --desc "..." --price 19.9 --image "/uploads/cover.png" [--preset]
python3 scripts/xyctl.py publish draft-update <listing_id> --price 18.8 [--preset on|off]
python3 scripts/xyctl.py publish approve <listing_id>
python3 scripts/xyctl.py publish run <listing_id> --dry-run
python3 scripts/xyctl.py publish run <listing_id> [--account-id 1] [--allow-duplicate]
```

### Suppliers (`generic_http`), Delivery Rules & Card Stock
```bash
# Suppliers
python3 scripts/xyctl.py suppliers adapters
python3 scripts/xyctl.py suppliers list
SUPPLIER_API_KEY="<YOUR_API_KEY>" python3 scripts/xyctl.py suppliers create \
  --name "Primary HTTP Supplier" --adapter generic_http --base-url "https://api.example.com/v1" --api-key-env SUPPLIER_API_KEY
python3 scripts/xyctl.py suppliers test 1
python3 scripts/xyctl.py suppliers catalog 1 --q notion

# Delivery Rules (text / stock / supplier / webhook)
python3 scripts/xyctl.py products list
python3 scripts/xyctl.py products create \
  --sku-code "notion" --name "Notion Plus 12月" --mode supplier --price 13.9 \
  --supplier-id 1 --upstream-sku "<UPSTREAM_PRODUCT_ID>" --margin-guard true --min-profit 2.0 \
  --template "您的账号：{delivered}"
python3 scripts/xyctl.py products test-delivery 1

python3 scripts/xyctl.py products create \
  --sku-code "vip-month" --name "VIP月卡" --mode stock --price 19.9 \
  --template "您的卡密：{content}\n感谢惠顾！" --keywords "VIP月卡,月卡激活码" --low-stock-alert 3

python3 scripts/xyctl.py products create \
  --sku-code "ext-sku" --name "外部API直充" --mode webhook --price 29.9 \
  --webhook-url "https://vendor.example.com/api/v1/fulfill" --webhook-method POST \
  --webhook-headers '{"Authorization":"Bearer <VENDOR_TOKEN>"}' --webhook-field "content"
python3 scripts/xyctl.py products test-webhook <product_id>

# Local FIFO Card Stock
python3 scripts/xyctl.py stock add --product-id 2 --file ./cards.txt
python3 scripts/xyctl.py stock add --product-id 2 --lines "CODE-001" "CODE-002"
python3 scripts/xyctl.py stock list --product-id 2 --consumed false
```

### Orders, Chat & Auto-Reply Rules
```bash
python3 scripts/xyctl.py orders sync --account-id 1
python3 scripts/xyctl.py orders list --status pending_ship --limit 50
python3 scripts/xyctl.py orders detail <order_id>
python3 scripts/xyctl.py orders summary

# Tier 2: Dry-run before manual fulfill / retry / confirm virtual shipment
python3 scripts/xyctl.py orders fulfill <order_id> --dry-run
python3 scripts/xyctl.py orders fulfill <order_id> --force-retry
python3 scripts/xyctl.py orders ship <order_id> --dry-run
python3 scripts/xyctl.py orders ship <order_id>

# Buyer messages, IM conversations & auto-reply rules
python3 scripts/xyctl.py chat conversations --unread-only
python3 scripts/xyctl.py chat thread <conv_id> --limit 50
python3 scripts/xyctl.py chat reply <conv_id> --content "您好，请查收" --dry-run
python3 scripts/xyctl.py messages list --account-id 1 --limit 50
python3 scripts/xyctl.py messages send --account-id 1 --conversation-id <cid> --receiver-id <uid> --content "您好" --dry-run
python3 scripts/xyctl.py rules list
python3 scripts/xyctl.py rules create --name "发货时效" --keyword "在吗" --match-type contains --reply-text "24小时自动秒发，拍下即发～"
```

---

## 3. Semantic MCP Tool Map (`xianyu-personal` at `/mcp`)

Inspect live schemas anytime via `python3 scripts/xyctl.py mcp tools`.

- **`system_status`**: Global health, dashboard counts, `low_stock_products`, `suppliers`, `recent_audits`.
- **`list_accounts`** / **`manage_account`**: List accounts or `add` / `update_cookie` / `toggle` / `verify` / `delete`.
- **`qr_login`**: `start` / `poll` Passport QR login.
- **`sync_and_list_items`**: `list` / `sync` / `summary` / `full_sync` / `sync_status`.
- **`operate_item`**: `shelve` / `unshelve` / `polish` / `bind` / `delete` / `edit` (`dry_run=true` first).
- **`market_search`**: Competitor prices, want counts, median & suggested price.
- **`upload_or_list_media`**: `list` / `register_local` (`/uploads` assets; use `xyctl.py publish upload-media` for remote binary upload).
- **`create_or_publish_listing`**: `categories` / `addresses` / `ai_copy` / `list` / `create` / `update` / `approve` / `delete` / `publish` (`is_preset=true` for reusable product cards with optional `product_id`, `dry_run=true` first on `publish`).
- **`manage_supplier`**: `list` / `get` / `create` / `update` / `delete` / `test` / `catalog` / `adapters`.
- **`manage_delivery_product`**: `list` / `create` / `update` / `delete` / `test_delivery` / `test_webhook`.
- **`manage_card_stock`**: `list` / `add` / `delete`.
- **`list_and_sync_orders`** / **`fulfill_or_ship_order`**: `list` / `detail` / `summary` / `sync` / `history_sync` / `sync_status`, plus `fulfill` / `ship` (`dry_run=true` default).
- **`messages_and_reply`** / **`manage_reply_rules`**: `conversations` / `thread` / `sync` / `reply` / `mark_read` / `list` / `send` (`dry_run=true` default), plus `contains` / `exact` / `regex` rules CRUD.

For REST payloads, webhook schemas (`Idempotency-Key: xy-{order_no}`), and error recovery, see [api-and-webhook-contract.md](./api-and-webhook-contract.md).
