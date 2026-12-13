---
name: foolproof-ux
description: >-
  Idiot-proof ("白痴级易用") unified single-mode product design, auto-retiring
  first-time onboarding, inline progressive disclosure, plain-Chinese
  copywriting, mobile responsiveness, and WCAG a11y system for xyhub. Read
  before designing, writing, or auditing any xyhub UI.
---

# Foolproof UX System (`foolproof-ux`)

Design standard for `xyhub` so a complete first-time Xianyu seller ("白痴用户") immediately understands every screen, state, and button in **< 3 seconds without reading docs**, while keeping **100% of multi-channel & power-user capabilities** smoothly accessible in **ONE unified interface** (no Simple/Pro mode toggle).

---

## 1. Core Principles

1. **Unified Single-Mode Architecture (Zero Mode Splits)**
   - **Never split the app into Simple vs. Pro modes (`小白极简版 / 专业全能版`).** Maintaining two modes forces users to hunt for hidden features and adds cognitive overhead.
   - Deliver **ONE clean, self-explanatory interface**: primary daily actions sit front-and-center in plain Chinese, while low-level technical parameters (custom SMTP ports, CookieCloud/raw Cookie paste, developer CLI/MCP tokens, proxy URLs, multi-SKU rules) live inside clean **inline collapsible accordions or drawers** on the same page.
2. **Auto-Retiring First-Time Onboarding (`useOnboarding`)**
   - First-time setup (`🚀 新手开店引导`) guides new users through 4 live milestones:
     ① 绑定闲鱼账号 → ② 配好自动发货规则并绑定在售宝贝 → ③ 开启至少 1 个手机通知渠道 → ④ 开启 24 小时自动发货总开关。
   - **Never clutter the left sidebar permanently**: once all 4 steps complete (or the user clicks `"完成并收起开店向导"`), completion latches in `localStorage['xyhub_onboarding_completed'] = '1'` and the onboarding entry **automatically disappears from the sidebar** (even if an account temporarily disconnects later).
   - Users can revisit `/quickstart` anytime via `"重新查看新手 4 步开店向导"` in `系统设置` (`basic` tab) or `⌘K` Command Palette (`reopenOnboarding()`).
3. **Don't Make Me Think & Nielsen Heuristics**
   - **Visibility of System Status**: Show unmistakable status pills (`🟢 24小时自动发货：开启中` vs `⏸️ 自动发货已暂停（点此开启）`).
   - **Zero-Duplication Navigation**: Group closely related sub-features under one cohesive sidebar entry (e.g., `自动发货` covers 发货规则 / 卡密库存 / 货源代发 / 缺货保护 via in-page tabs) instead of repeating 4 redundant links in the sidebar.
   - **Recognition over Recall**: Offer **1-Click Starter Templates** and **1-Click Dry-Run Simulation (`模拟测试发货`)** so sellers verify behavior with confidence.
   - **Calm Error Recovery**: Surface exact human-readable reasons and 1-click recovery buttons (`立即扫码恢复` / `立即补发`).

---

## 2. Shared Primitives & Signatures

- **Auto-Hiding Onboarding Hook (`@/hooks/useOnboarding`)**:
  ```tsx
  import { useOnboarding } from '@/hooks/useOnboarding'
  const {
    steps,
    completedCount,
    progressPct,
    isCompleted,
    isLoading,
    dismissOnboarding,
    reopenOnboarding,
  } = useOnboarding()
  ```
  Tracks the 4 setup steps from live queries (`accounts`, `products`, `items`, `settings`), auto-latches `localStorage['xyhub_onboarding_completed'] = '1'` on 4/4 completion or `dismissOnboarding()`, and exposes `reopenOnboarding()` to clear the latch and navigate to `/quickstart`.
- **Grouped Page Switcher (`@/components/common/SectionSubNav`)**:
  ```tsx
  import { SectionSubNav } from '@/components/common/SectionSubNav'
  <SectionSubNav items={[
    { to: '/items', label: '📦 在售宝贝', description: '改价、上下架、绑发货', badge: 12 },
    { to: '/publish', label: '✨ 发新宝贝', description: 'AI写文案、违禁词检测' },
    { to: '/cards', label: '🗂️ 宝贝模板', description: '保存模板一键重发' },
  ]} />
  ```
- **Step-by-Step Banner (`@/components/common/NoviceGuideCard`)**:
  Numbered `① ② ③` visual steps at top of workflow pages, supporting optional `done`, `actionLabel`, and `onClick`, collapsible into `localStorage` once learned.

---

## 3. Unified Sidebar Structure & Plain-Chinese Glossary

### Unified Sidebar (`APP_NAV_GROUPS`)
- *(Conditional setup card ONLY while `!onboarding.isCompleted && !onboarding.isLoading`)*: `🚀 新手开店引导` (`已完成 X/4` mini progress bar)
- **经营台**: `今日总览` (`/dashboard`)
- **商品与曝光**: `在售宝贝` (`/items`), `发新宝贝` (`/publish`), `宝贝模板` (`/cards`)
- **自动发货与渠道**: `自动发货` (`/delivery/rules`, active for `/delivery/*`), `多渠道与提卡` (`/hub`, active for `/hub` & `/channels`)
- **订单与客服**: `订单管理` (`/orders` with pending badge), `买家会话` (`/chat`), `智能秒回` (`/rules`, active for `/rules` & `/autoreply`)
- **账号与设置**: `闲鱼账号` (`/accounts`), `系统设置` (`/settings`)

### Plain-Chinese Zero-Jargon Glossary

| Technical / Backend Term | Unified Plain Chinese |
|---|---|
| 全局自动化 | **24小时自动发货** |
| 实时推流 / SSE 已连接 | **系统值守正常** |
| 触达同步 | **刷新闲鱼** |
| 履约策略 / 发货规则 | **自动发货 / 发货规则（拍下发什么）** |
| 固定文本履约 (`text`) | **📄 发固定内容（网盘链接 / 教程 / 固定密码）** |
| 本地卡密池 (`stock`) | **🔑 发一单一码卡密（发完自动扣减）** |
| 供应商 API 履约 (`supplier`) | **⚡ 货源自动代发（免囤货）** |
| SKU 规格映射 (`SpecMappings`) | **🧩 多规格分别发货（周卡/月卡/年卡）** |
| 上游巡检 (`Watchdog`) | **🛡️ 缺货自动保护（没货自动改高价防误拍）** |
| 曝光擦亮 / 僵尸重发 | **✨ 免费擦亮蹭曝光 / 旧宝贝翻新重发** |
| 凭证异常 / Cookie 保活续期 | **闲鱼号掉线需重登 / 自动续期防掉线** |
| 维权证据包 | **🛡️ 防白嫖维权证据包** |

---

## 4. Layout, Visual Hierarchy & Mobile Rules

1. **Visual 1-2-3 Choice Cards over Cryptic Dropdowns**
   - Render clickable choice cards/pills with **Icon/Emoji + Bold Plain Title + 1-Line Explanation**.
2. **Zero Horizontal Scrollbars on Tabs & Sub-Navs**
   - Every `[data-slot="tabs-list"]` and `SectionSubNav` MUST wrap (`flex-wrap h-auto`) so `scrollWidth <= clientWidth` on both `1440×900` desktop and `390×844` mobile.
3. **Mobile-First Thumb Ergonomics (`390×844`)**
   - Mobile displays a fixed 5-item bottom thumb bar (`总览 /dashboard`, `宝贝 /items`, `自动发货 /delivery/rules`, `订单 /orders`, `会话 /chat`) with safe-area padding (`pb-safe`) and extra bottom clearance on `<main>`.
   - Data tables MUST provide a clean mobile card stack (`md:hidden`) alongside the desktop table (`hidden md:block`).
   - Split master-detail views (like Chat) must show full-width list or full-width detail on `< md` with a prominent `← 返回列表` button.

---

## 5. Accessibility & Audit Standards (`a11y-debugging`)

All UI must pass Chrome DevTools / Lighthouse accessibility checks in **Light & Dark** themes:

- **Tap Targets**: Primary interactive elements, nav items, filter pills, and mobile actions must be **>= 44×44px** (minimum `>= 40px` height on compact desktop secondary buttons) with `>= 8px` spacing between adjacent targets.
- **Color Contrast (WCAG AA)**:
  - Normal text: **>= 4.5:1** contrast ratio against its effective background.
  - Large text (`>= 18pt` or `>= 14pt bold`) & active UI boundaries: **>= 3.0:1**.
  - **Pitfall rule**: Inside active `bg-primary` pills/buttons, always use `text-primary-foreground` (never `text-muted-foreground`).
- **Semantics, Labels & Keyboard**:
  - Exactly one `<h1>` per page (rendered by `<PageHeader />`), followed by logical `<h2>`/`<h3>` without skipping levels.
  - Zero orphaned `<input>`, `<select>`, or `<textarea>` elements — every control must have an associated `<label htmlFor>`, wrapping `<label>`, or explicit `aria-label`.
  - Icon-only buttons MUST have descriptive `aria-label` (e.g., `aria-label="打开导航菜单"`).
  - Visible `:focus-visible` ring on all interactive buttons, links, and cards.
