# xyhub

**轻量级 Go 单二进制 + React (`shadcn/ui`) 多渠道数字商品自动化履约中枢**  
*Ultra-lightweight Go + React 19 (`shadcn/ui`) Multi-Channel Digital Goods Fulfillment Hub for Xianyu, SellAuth, GGSel/Digiseller & Private Storefronts — with Built-in MCP & Native CLI.*

[![Build & Publish GHCR](https://github.com/wrs0918/xyhub/actions/workflows/docker-publish.yml/badge.svg)](https://github.com/wrs0918/xyhub/actions/workflows/docker-publish.yml)
[![GHCR Image](https://img.shields.io/badge/GHCR-ghcr.io%2Fwrs0918%2Fxyhub-blue?logo=docker)](https://github.com/wrs0918/xyhub/pkgs/container/xyhub)
[![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev/)
[![React](https://img.shields.io/badge/React-19%20%2B%20shadcn%2Fui-111827?logo=react)](https://ui.shadcn.com/)
[![License](https://img.shields.io/badge/License-GPLv3-green.svg)](./LICENSE)

---

## 为什么选择 xyhub v2？

`xyhub v2` 是一次彻底的架构重写：使用纯 Go（`CGO_ENABLED=0`，内嵌 `modernc.org/sqlite` 与 `go:embed` React 19 `shadcn/ui` 前端）取代原有的 Python + FastAPI + OpenCV 技术栈，将单个容器镜像压缩至 **~25MB**、空载内存降至 **~25MB**，同时原生扩展为**国内 + 出海多渠道统一履约中枢**。

### 性能与体积对比（v2 Go vs v1 Legacy Python）

| 指标 | xyhub v2 (Go + React `shadcn/ui`) | v1 Legacy (Python + FastAPI + OpenCV) |
| :--- | :--- | :--- |
| **二进制 / 运行时** | 单静态二进制 (~14MB，零运行时依赖) | Python 3.12 + Uvicorn + 多重依赖 |
| **Docker 镜像体积** | **~25 MB** (`alpine:3.21`, `amd64` + `arm64`) | ~450 MB |
| **空载内存占用** | **~25 MB** | ~180 MB |
| **冷启动时间** | **< 100 ms** | ~3–5 s |
| **前端控制台** | React 19 + Tailwind v4 + `shadcn/ui` (内嵌单二进制) | 传统模板 / 分离静态页 |
| **数据库兼容性** | 100% 向下兼容既有 SQLite (`data/xianyu.db`) | SQLite (`aiosqlite`) |

---

## 系统架构

```mermaid
flowchart LR
    subgraph Channels["多渠道订单入口"]
        XY["闲鱼多账号<br/>WebSocket IM + 轮询"]
        SA["SellAuth<br/>HMAC Dynamic Delivery"]
        GG["GGSel / Digiseller<br/>uniquecode 核销自动发货"]
        WH["通用 Inbound Webhook<br/>私有站 / 发卡网"]
        RD["内置 /redeem<br/>自助核销发卡页"]
    end

    subgraph Core["xyhub 单二进制引擎 (Go)"]
        API["chi REST API + Embedded React SPA"]
        FUL["统一履约引擎<br/>幂等去重 + 利润守卫"]
        SAFE["风控与合规引擎<br/>违禁词扫描 / 抖动 / 熔断 / 证据包"]
        WD["上游货源 Watchdog<br/>缺货/涨价自动下架"]
        MCP["内置 MCP (/mcp) + xyhub ctl"]
        DB[("SQLite (WAL)<br/>data/xianyu.db")]
    end

    subgraph Upstream["货源与通知"]
        SUP["上游供应商<br/>Generic HTTP / Webhook"]
        STK["本地卡密库存<br/>FIFO 原子锁定"]
        NTF["企微智能机器人 / Webhook<br/>告警与成交推送"]
    end

    XY & SA & GG & WH & RD --> API
    API --> FUL
    FUL --> SAFE
    FUL --> SUP & STK
    WD --> SUP
    WD -.->|缺货/倒挂自动下架| XY
    API & FUL & WD & MCP --> DB
    SAFE & FUL --> NTF
```

---

## 核心能力

### 1. 闲鱼多账号全链路运营
- **扫码登录与 Cookie 保活**：支持手机闲鱼扫码、Cookie 自动刷新、多账号隔离运行。
- **WebSocket IM 实时监听与自动回复**：支持关键词/AI 规则回复、防风控随机抖动延迟。
- **商品卡片与一键发布**：内置商品草稿/预设库、本地图片上传、高德 POI 选址、定时擦亮、上下架与改价。

### 2. 多渠道统一履约中枢（国内 + 出海）
- **SellAuth Dynamic Delivery**：原生支持 `X-SellAuth-Signature` HMAC-SHA256 验签与动态卡密/账号实时返回。
- **GGSel / Digiseller 自动发货**：自动校验买家 `uniquecode`，幂等拉取库存/上游货源并回写凭证。
- **通用 Inbound Webhook**：支持自定义 HMAC 签名头与字段映射，快速接入任意自建独立站或发卡平台。
- **内置 `/redeem` 自助核销页**：无需第三方发卡系统，后台批量生成兑换码，买家访问 `/redeem` 即可自助核销领卡。

### 3. 五大实战优化（专为数字虚拟商品打造）
1. **上游货源 Watchdog 自动下架**：定时巡检上游货源价格与库存；一旦出现**缺货或成本倒挂**，自动下架对应闲鱼/渠道商品并推送告警，彻底杜绝超卖与亏本单。
2. **闲鱼合规违禁词扫描 & 发送抖动**：上架与回复前实时扫描高危违禁词/引流词并给出替换建议；所有写入操作均经由 `RiskGuard` 节流与随机抖动，遇到 `RGV587` / `SESSION_EXPIRED` 自动熔断。
3. **防白嫖一键举证证据包**：每笔订单自动记录发货快照、上游流水、时间戳与买家交互，支持一键导出结构化争议举证包（`GET /api/orders/{id}/evidence-pack` 或 `xyhub ctl orders evidence <id>`），大幅提升闲鱼小法庭/平台申诉胜率。
4. **分渠道真实净利润统计**：自动扣除各渠道手续费率、上游采购成本与退款损耗，在控制台实时呈现按渠道、按 SKU 的真实净利润与风险调整收益。
5. **100% 向下兼容与 Agent 原生友好**：直接挂载旧版 `data/xianyu.db` 无缝升级；内置 Streamable HTTP MCP 服务端（`POST /mcp`）以及零依赖原生 CLI（`xyhub ctl` / `scripts/xyctl.py`），可被任意 AI Agent 直接接管运维。

---

## 快速开始

### 方式一：Docker Compose 一键部署（推荐）

```bash
# 1. 下载配置模板
curl -fsSLO https://raw.githubusercontent.com/wrs0918/xyhub/main/docker-compose.yml
curl -fsSLO https://raw.githubusercontent.com/wrs0918/xyhub/main/.env.example
cp .env.example .env

# 2. 编辑 .env，至少修改 ADMIN_PASSWORD（建议 12 位以上）
nano .env

# 3. 启动服务（自动拉取多架构镜像 ghcr.io/wrs0918/xyhub:latest，支持 amd64 / arm64）
docker compose up -d
```

启动后访问 `http://<你的IP>:8080` 登录管理后台（自助核销页位于 `http://<你的IP>:8080/redeem`）。

### 方式二：源码编译单二进制

前置依赖：Go 1.26+、Node.js 22+。

```bash
git clone https://github.com/wrs0918/xyhub.git
cd xyhub

# 构建前端并编译纯 Go 静态单二进制
npm --prefix web ci && npm --prefix web run build
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o xyhub ./cmd/xyhub

# 配置环境变量并运行
cp .env.example .env
./xyhub serve
```

### 可选落盘加密（`ENCRYPT_SECRETS_AT_REST`）

`xyhub` 支持使用 `SECRET_KEY`（经 HKDF-SHA256 派生 AES-256-GCM 密钥，密文格式 `enc:v1:<base64(nonce|ciphertext)>`）对 SQLite 中的敏感凭证进行可选落盘加密，覆盖 `accounts.cookie`、`suppliers.api_key` / `suppliers.config_json` 以及敏感 `settings`（`api_token`、`ai_api_key`、`ai_proxy_url`、`amap_key`、`cookiecloud_password`、`notify_channels_json`、`notify_wecom_secret`、`notify_webhook_url`）：

- 在 `.env` 中设置至少 **16 位**的 `SECRET_KEY` 并将 `ENCRYPT_SECRETS_AT_REST=true`（默认 `false`），启动时会自动执行幂等迁移将历史明文敏感记录加密为 `enc:v1:`。
- 只要配置了有效的 `SECRET_KEY`（≥ 16 字符），即使 `ENCRYPT_SECRETS_AT_REST=false`，读取阶段也会自动解密已有的 `enc:v1:` 记录并兼容历史明文。
- 若开启了 `ENCRYPT_SECRETS_AT_REST=true` 但 `SECRET_KEY` 缺失或不足 16 字符，启动日志会输出 `ERROR` 并拒绝启用加密（保持明文写入，不中断启动）。
- **降级回旧版本二进制前**：请先在当前版本下执行解密命令，将数据库内所有 `enc:v1:` 字段还原为明文，再替换旧版二进制：

```bash
./xyhub decrypt-secrets --env .env [--db data/xianyu.db]
```

---

## CLI 与 AI Agent (MCP) 集成

### 1. 原生 Go CLI (`xyhub ctl`)

```bash
export XYHUB_URL="http://127.0.0.1:8080"
export XYHUB_API_TOKEN="<在后台设置页获取的 API_TOKEN>"

xyhub ctl status                        # 健康检查
xyhub ctl dashboard                     # 全局概览
xyhub ctl compliance "代充 微信联系"     # 上架前违禁词合规扫描
xyhub ctl channels                      # 查看多渠道配置
xyhub ctl redeem generate 1 10          # 为商品 #1 批量生成 10 个核销码
xyhub ctl orders evidence 42            # 导出订单 #42 的防白嫖举证证据包
xyhub ctl profit 30                     # 查看近 30 天分渠道真实净利润
```

同时保留了零依赖 Python 全功能脚本 `scripts/xyctl.py`（仅使用 Python 标准库，支持图片上传、卡密文件批量导入及 `--dry-run` 预演）。

### 2. Streamable HTTP MCP 接入

在支持 MCP 的客户端（Claude Desktop / Cursor / Antigravity 等）中配置：

```json
{
  "mcpServers": {
    "xyhub": {
      "serverUrl": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer <YOUR_API_TOKEN>"
      }
    }
  }
}
```

---

## 2026 虚拟数字商品多渠道运营与合规建议

| 渠道 | 适合品类 | 结算与费率参考 | 关键风控 / 合规要点 |
| :--- | :--- | :--- | :--- |
| **闲鱼** | 国内低客单价会员、软件激活码、代充 | 支付宝实时结算，基础软件服务费 ~0.6% | 严禁站外引流词（微/Q/vx）与敏感版权词；发货前用内置**合规扫描**体检，保留**证据包**应对仅退款 |
| **SellAuth** | 出海 SaaS / AI / 游戏 Key 独立站 | Stripe / Crypto / PayPal，灵活费率 | 务必开启 HMAC 验签，配合 Watchdog 防止汇率波动或上游缺货导致的成本倒挂 |
| **GGSel / Digiseller** | 俄语区 / 全球数字 Key 与订阅 | 平台托管结算（需计入平台抽成与提现损耗） | 严格校验 `uniquecode` 幂等性，避免重复核销发卡 |
| **私域 `/redeem` 核销页** | 复购老客、社群团购、卡密批发 | 零渠道抽成 | 批量生成一次性兑换码，结合卡密 FIFO 锁与企微告警实时监控库存水位 |

---

## 新增自动化与治理能力

- **统一自动执行记录（`/items?tab=runs`）**：集中记录自动擦亮、自动评价、催收货、僵尸重发、增长实验、平台移除探测、图片合规检测、待付款改价、二人小刀免拼、自动求小红花、评价赠品、首次咨询欢迎语及外部 Agent 回复，告别自动化黑盒。
- **平台移除探测与提醒**：完整商品同步时自动识别原本在售/审核中但消失的商品，执行只读详情探测并推送疑似违规告警，在「在售宝贝 → 平台移除」集中展示并支持手动补查。
- **主图 + 详情图全量 OCR 合规门控**：覆盖主图与全部详情/图集图片（含 24h URL 缓存），并在商品编辑抽屉提供「检测图片文字违规」手动体检。
- **交易自动化闭环**：待付款订单手动/自动改价（受保底线 Fail-Closed 保护）、二人小刀分阶段自动免拼、完成后自动求小红花、买家评价后自动发赠品（带同买家每日 1 次防刷限制）。
- **客服与外部 Agent 增强**：官方系统用户（`100` / `1400` 闲小蜜）防误触与零未读红点、首次咨询欢迎语、多商品范围/仅回一次/转人工暂停规则、买家连发消息防抖合并、增量同步人工回复自动暂停 AI、外部 Agent 工作流（Dify / FastGPT / Webhook v1）、聊天快捷短语与买家备注。
- **账号独立代理与批量铺货**：支持账号级 HTTP/HTTPS/SOCKS5 代理（失败即停、绝不回落本机 IP）、鱼小铺多规格发布结构与 CSV/TSV 批量合规导入模板。

## 参考与致谢（Referenced & Related Projects）

本项目在架构演进与闲鱼自动化协议实践过程中，参考并借鉴了以下优秀开源项目的公开设计与社区经验（按协议兼容原则独立实现）：

- [Christ9038/Ydisks-Xianyu-Helper](https://github.com/Christ9038/Ydisks-Xianyu-Helper)（Apache-2.0）：Go + React 闲鱼多账号管理与自动发货系统；参考了其待付款自动改价、二人小刀自动免拼、自动求小红花、评价赠品同买家每日防刷、账号级出站代理阻断、Dify/FastGPT 协议对接与幂等任务检查点设计。
- [shaxiu/XianyuAutoAgent](https://github.com/shaxiu/XianyuAutoAgent)（GPL-3.0）：7×24 AI 闲鱼值守客服机器人；参考了其多场景意图路由、阶梯议价与买家连发消息合并思路。
- [chemmhi/FishAgent](https://github.com/chemmhi/FishAgent)（AGPL-3.0）：事实驱动的闲鱼 AI 运营平台；参考了其平台官方系统用户 ID 池（如闲小蜜 `1400`）防误触与运行动态可观测面板设计。
- [zhinianboke/xianyu-auto-reply](https://github.com/zhinianboke/xianyu-auto-reply)（AGPL-3.0）：闲鱼 WebSocket 消息链路、关键词回复与虚拟卡密自动发货早期开源实践。
- [Usagi-org/ai-goofish-monitor](https://github.com/Usagi-org/ai-goofish-monitor)（MIT）与 [Domainsun/awesome-chinese-secondhand-slang](https://github.com/Domainsun/awesome-chinese-secondhand-slang)（MIT）：闲鱼行情监控分析与二手平台敏感词/暗语合规避坑参考。

## 安全与免责声明

- 本项目仅供个人合法合规的数字商品库存管理、自动化客服与多渠道履约研究使用，严禁用于任何违法违规或侵犯第三方权益的用途。
- 请务必为公网部署配置反向代理 + HTTPS，并设置高强度 `ADMIN_PASSWORD` 与独立 `API_TOKEN`。
- `data/` 目录包含您的 SQLite 数据库与凭据，请做好定期本地加密备份，切勿提交至任何公开代码仓库。

## License

[GNU General Public License v3.0](./LICENSE)
