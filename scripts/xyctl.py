#!/usr/bin/env python3
"""xyctl.py — Universal zero-dependency CLI for Personal Multi-Account Xianyu Manager.

Works on any macOS / Linux Python 3.9+ using only the Python standard library
(urllib, argparse, json, mimetypes, pathlib). No virtualenv activation required.

Environment variables & .env resolution order:
  Base URL : --url / --nas > XYHUB_URL > XIANYU_URL > .env XYHUB_URL/XIANYU_URL > http://127.0.0.1:8080
  API Token: --token       > XYHUB_API_TOKEN > XIANYU_API_TOKEN > API_TOKEN > .env
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import ipaddress
import json
import mimetypes
import os
from pathlib import Path
import sys
from typing import Any, IO, Mapping, Sequence
import urllib.error
import urllib.parse
import urllib.request
import uuid

DEFAULT_LOCAL_URL = "http://127.0.0.1:8080"
DEFAULT_MCP_SERVER_NAME = "xyhub"
DEFAULT_ANTIGRAVITY_MCP_PATH = Path("~/.gemini/antigravity/mcp_config.json")


class CLIError(Exception):
    """Raised for controlled CLI usage, HTTP, or connection errors."""

    def __init__(self, message: str, exit_code: int = 1, payload: Any = None) -> None:
        super().__init__(message)
        self.message = message
        self.exit_code = exit_code
        self.payload = payload


@dataclass(frozen=True)
class ClientConfig:
    base_url: str
    token: str
    timeout: float = 30.0
    json_output: bool = False
    use_proxy: bool = False


def load_dotenv_file(path: Path) -> dict[str, str]:
    """Parse a simple KEY=VALUE .env file without external dependencies."""
    result: dict[str, str] = {}
    if not path.is_file():
        return result
    try:
        content = path.read_text(encoding="utf-8")
    except OSError:
        return result

    for raw_line in content.splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export ") :].strip()
        if "=" not in line:
            continue
        key, value = line.split("=", 1)
        key = key.strip()
        value = value.strip()
        if value and value[0] in ("'", '"'):
            quote = value[0]
            end_idx = value.find(quote, 1)
            if end_idx != -1:
                value = value[1:end_idx]
            else:
                value = value[1:]
        elif " #" in value:
            value = value.split(" #", 1)[0].strip()
        if key:
            result[key] = value
    return result


def discover_dotenv(
    explicit_env_file: str | None = None,
    cwd: Path | None = None,
) -> dict[str, str]:
    """Load merged .env values from repo root and/or current working directory."""
    if explicit_env_file:
        return load_dotenv_file(Path(explicit_env_file).expanduser())

    repo_root = Path(__file__).resolve().parent.parent
    work_dir = (cwd or Path.cwd()).resolve()
    merged: dict[str, str] = {}
    for candidate in (repo_root / ".env", work_dir / ".env"):
        merged.update(load_dotenv_file(candidate))
    return merged


def normalize_base_url(url: str) -> str:
    cleaned = url.strip().rstrip("/")
    if cleaned.endswith("/mcp"):
        cleaned = cleaned[: -len("/mcp")].rstrip("/")
    if not cleaned.startswith(("http://", "https://")):
        cleaned = f"http://{cleaned}"
    return cleaned


def resolve_config(
    args: argparse.Namespace,
    environ: Mapping[str, str] | None = None,
    cwd: Path | None = None,
) -> ClientConfig:
    env = dict(os.environ if environ is None else environ)
    dotenv = discover_dotenv(getattr(args, "env_file", None), cwd=cwd)

    raw_url = getattr(args, "url", None)
    if not raw_url:
        if getattr(args, "nas", False):
            raw_url = (
                env.get("XYHUB_NAS_URL")
                or env.get("XIANYU_NAS_URL")
                or dotenv.get("XYHUB_NAS_URL")
                or dotenv.get("XIANYU_NAS_URL")
                or env.get("XYHUB_URL")
                or env.get("XIANYU_URL")
                or dotenv.get("XYHUB_URL")
                or dotenv.get("XIANYU_URL")
                or DEFAULT_LOCAL_URL
            )
        else:
            raw_url = (
                env.get("XYHUB_URL")
                or env.get("XIANYU_URL")
                or dotenv.get("XYHUB_URL")
                or dotenv.get("XIANYU_URL")
                or DEFAULT_LOCAL_URL
            )

    token = (
        getattr(args, "token", None)
        or env.get("XYHUB_API_TOKEN")
        or env.get("XIANYU_API_TOKEN")
        or env.get("API_TOKEN")
        or dotenv.get("XYHUB_API_TOKEN")
        or dotenv.get("XIANYU_API_TOKEN")
        or dotenv.get("API_TOKEN")
        or ""
    ).strip()

    return ClientConfig(
        base_url=normalize_base_url(raw_url),
        token=token,
        timeout=float(getattr(args, "timeout", 30.0)),
        json_output=bool(getattr(args, "json", False)),
        use_proxy=bool(getattr(args, "use_proxy", False)),
    )


def _should_bypass_proxy(url: str) -> bool:
    parsed = urllib.parse.urlparse(url)
    host = (parsed.hostname or "").lower()
    if host in {"localhost", "127.0.0.1", "::1"} or host.endswith(".local"):
        return True
    try:
        ip = ipaddress.ip_address(host)
        return ip.is_private or ip.is_loopback or ip.is_link_local
    except ValueError:
        return False


def build_multipart_body(
    field_name: str,
    file_path: Path,
    extra_fields: Mapping[str, str] | None = None,
    boundary: str | None = None,
) -> tuple[bytes, str]:
    """Construct an RFC 7578 multipart/form-data payload using stdlib only."""
    resolved = file_path.expanduser()
    if not resolved.is_file():
        raise CLIError(f"Media file not found: {resolved}", exit_code=2)

    chosen_boundary = boundary or f"xyctl-{uuid.uuid4().hex}"
    guessed_mime, _ = mimetypes.guess_type(resolved.name)
    if not guessed_mime:
        ext = resolved.suffix.lower()
        guessed_mime = {
            ".png": "image/png",
            ".jpg": "image/jpeg",
            ".jpeg": "image/jpeg",
            ".webp": "image/webp",
            ".gif": "image/gif",
            ".mp4": "video/mp4",
            ".mov": "video/quicktime",
        }.get(ext, "application/octet-stream")

    chunks: list[bytes] = []
    for k, v in (extra_fields or {}).items():
        chunks.append(f"--{chosen_boundary}\r\n".encode("utf-8"))
        chunks.append(
            f'Content-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode("utf-8")
        )

    safe_filename = resolved.name.replace('"', "_")
    chunks.append(f"--{chosen_boundary}\r\n".encode("utf-8"))
    chunks.append(
        (
            f'Content-Disposition: form-data; name="{field_name}"; '
            f'filename="{safe_filename}"\r\n'
            f"Content-Type: {guessed_mime}\r\n\r\n"
        ).encode("utf-8")
    )
    chunks.append(resolved.read_bytes())
    chunks.append(f"\r\n--{chosen_boundary}--\r\n".encode("utf-8"))

    body = b"".join(chunks)
    content_type = f"multipart/form-data; boundary={chosen_boundary}"
    return body, content_type


class XianyuClient:
    """Thin stdlib HTTP client for the Xianyu Personal Manager REST & MCP API."""

    def __init__(self, config: ClientConfig) -> None:
        self.config = config

    def request(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | None = None,
        json_body: Any = None,
        raw_body: bytes | None = None,
        content_type: str | None = None,
    ) -> Any:
        url = f"{self.config.base_url}{path if path.startswith('/') else '/' + path}"
        if query:
            filtered = {
                k: ("true" if v is True else "false" if v is False else str(v))
                for k, v in query.items()
                if v is not None and v != ""
            }
            if filtered:
                sep = "&" if "?" in url else "?"
                url = f"{url}{sep}{urllib.parse.urlencode(filtered)}"

        headers: dict[str, str] = {
            "Accept": "application/json",
            "User-Agent": "xyctl/1.0",
        }
        if self.config.token:
            headers["Authorization"] = f"Bearer {self.config.token}"

        body_bytes: bytes | None = None
        if raw_body is not None:
            body_bytes = raw_body
            if content_type:
                headers["Content-Type"] = content_type
        elif json_body is not None:
            body_bytes = json.dumps(json_body, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json; charset=utf-8"

        req = urllib.request.Request(url, data=body_bytes, headers=headers, method=method.upper())
        if not self.config.use_proxy and _should_bypass_proxy(url):
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        else:
            opener = urllib.request.build_opener()

        try:
            with opener.open(req, timeout=self.config.timeout) as resp:
                raw = resp.read()
                if not raw:
                    return {"ok": True}
                text = raw.decode("utf-8", errors="replace")
                try:
                    return json.loads(text)
                except json.JSONDecodeError:
                    return {"raw": text}
        except urllib.error.HTTPError as exc:
            err_raw = exc.read().decode("utf-8", errors="replace") if exc.fp else ""
            parsed_err: Any = None
            detail = err_raw.strip() or exc.reason
            try:
                parsed_err = json.loads(err_raw)
                if isinstance(parsed_err, dict):
                    detail = str(
                        parsed_err.get("detail")
                        or parsed_err.get("error")
                        or parsed_err.get("message")
                        or err_raw
                    )
            except json.JSONDecodeError:
                parsed_err = {"status": exc.code, "error": detail}
            hint = ""
            if exc.code in (401, 403) and not self.config.token:
                hint = " (hint: set XIANYU_API_TOKEN or API_TOKEN in .env, or pass --token)"
            raise CLIError(
                f"HTTP {exc.code} on {method.upper()} {path}: {detail}{hint}",
                exit_code=1,
                payload=parsed_err or {"status": exc.code, "detail": detail},
            ) from exc
        except urllib.error.URLError as exc:
            raise CLIError(
                f"Connection failed ({self.config.base_url}): {exc.reason}",
                exit_code=3,
                payload={"ok": False, "error": str(exc.reason), "url": self.config.base_url},
            ) from exc

    def upload_media(self, file_path: Path) -> Any:
        body, content_type = build_multipart_body("file", file_path)
        return self.request(
            "POST",
            "/api/media/upload",
            raw_body=body,
            content_type=content_type,
        )


def build_mcp_config_entry(base_url: str, token: str) -> dict[str, Any]:
    mcp_url = f"{normalize_base_url(base_url)}/mcp"
    return {
        "serverUrl": mcp_url,
        "headers": {
            "Authorization": f"Bearer {token}",
        },
    }


def merge_mcp_config(
    existing: Mapping[str, Any] | None,
    server_name: str,
    entry: Mapping[str, Any],
) -> dict[str, Any]:
    merged: dict[str, Any] = dict(existing or {})
    servers = merged.get("mcpServers")
    if not isinstance(servers, dict):
        servers = {}
    else:
        servers = dict(servers)
    servers[server_name] = dict(entry)
    merged["mcpServers"] = servers
    return merged


# ---------------------------------------------------------------------------
# Argument parsing helpers
# ---------------------------------------------------------------------------


def _parse_bool(val: str) -> bool:
    lowered = val.strip().lower()
    if lowered in {"1", "true", "on", "yes", "y", "enable", "enabled"}:
        return True
    if lowered in {"0", "false", "off", "no", "n", "disable", "disabled"}:
        return False
    raise argparse.ArgumentTypeError(f"Expected boolean (on/off/true/false), got: {val!r}")


def _split_csv(values: Sequence[str] | None) -> list[str]:
    if not values:
        return []
    items: list[str] = []
    for raw in values:
        for part in raw.split(","):
            cleaned = part.strip()
            if cleaned:
                items.append(cleaned)
    return items


def _read_cookie_arg(args: argparse.Namespace) -> str:
    if getattr(args, "cookie", None):
        return str(args.cookie).strip()
    cookie_file = getattr(args, "cookie_file", None)
    if cookie_file:
        path = Path(cookie_file).expanduser()
        if not path.is_file():
            raise CLIError(f"Cookie file not found: {path}", exit_code=2)
        return path.read_text(encoding="utf-8").strip()
    raise CLIError("Pass either --cookie <str> or --cookie-file <path>", exit_code=2)


def _parse_json_object(raw: str, label: str) -> dict[str, Any]:
    try:
        parsed = json.loads(raw)
    except json.JSONDecodeError as exc:
        raise CLIError(f"Invalid JSON for {label}: {exc}", exit_code=2) from exc
    if not isinstance(parsed, dict):
        raise CLIError(f"{label} must be a JSON object", exit_code=2)
    return parsed


def _parse_address_arg(raw: str | None) -> dict[str, Any]:
    if not raw:
        return {}
    stripped = raw.strip()
    if stripped.startswith("{"):
        return _parse_json_object(stripped, "--address")
    parts = [p.strip() for p in stripped.split("/") if p.strip()]
    if len(parts) >= 2:
        return {
            "prov": parts[0],
            "city": parts[1],
            "area": parts[2] if len(parts) >= 3 else "",
        }
    return {"name": stripped}


# ---------------------------------------------------------------------------
# Compact human / LLM-friendly formatters
# ---------------------------------------------------------------------------


def _fmt_bool(v: Any) -> str:
    return "ON" if v else "OFF"


def _truncate(text: Any, limit: int = 64) -> str:
    s = " ".join(str(text or "").split())
    return s if len(s) <= limit else s[: limit - 1] + "…"


def _format_compact(command_key: str, data: Any) -> str:
    if command_key == "status" and isinstance(data, dict):
        return (
            f"status={data.get('status', 'unknown')} | "
            f"automation={_fmt_bool(data.get('automation'))} | "
            f"accounts={data.get('online_accounts', 0)}/{data.get('total_accounts', 0)} online"
        )

    if command_key == "dashboard" and isinstance(data, dict):
        lines = [
            "=== Xianyu Personal Dashboard ===",
            f"Automation : {_fmt_bool(data.get('automation_enabled'))}",
            f"Accounts   : {data.get('online_accounts', 0)}/{data.get('accounts', 0)} online",
            f"Items      : {data.get('items_online', 0)} online / {data.get('items_offline', 0)} offline (drafts: {data.get('drafts', 0)})",
            f"Orders     : {data.get('orders_total', 0)} total ({data.get('orders_pending', 0)} pending)",
        ]
        low_stock = data.get("low_stock_products") or []
        if low_stock:
            summary = ", ".join(
                f"{p.get('name') or p.get('sku_code')}({p.get('stock_available', 0)})"
                if isinstance(p, dict)
                else str(p)
                for p in low_stock
            )
            lines.append(f"Low Stock  : {summary}")
        audits = data.get("recent_audits") or []
        if audits:
            lines.append("Recent Audits:")
            for a in audits[:5]:
                if isinstance(a, dict):
                    lines.append(
                        f"  - [{a.get('created_at', '-')}] {a.get('action', '-')}: {_truncate(a.get('detail') or a.get('target', ''), 72)}"
                    )
        return "\n".join(lines)

    if command_key in {"settings.get", "settings.set"} and isinstance(data, dict):
        token = str(data.get("api_token") or "")
        masked_tok = f"{token[:6]}...{token[-4:]}" if len(token) > 12 else ("set" if token else "unset")
        return "\n".join(
            [
                f"automation={_fmt_bool(data.get('automation_enabled'))} | mcp={data.get('mcp_endpoint', '/mcp')} | api_token={masked_tok}",
                f"ai_model={data.get('ai_model') or '-'} (key_set={bool(data.get('ai_api_key_set'))}) | amap_key_set={bool(data.get('amap_key_set'))}",
                f"wecom_bot={data.get('notify_wecom_bot_id') or '-'} | webhook={data.get('notify_webhook_url') or '-'} | polish_hour={data.get('polish_hour', '-')}",
            ]
        )

    if command_key == "audit-logs" and isinstance(data, list):
        if not data:
            return "No audit logs."
        return "\n".join(
            f"[{row.get('id', '-')}] {row.get('created_at', '-')} | {row.get('actor', '-')} | {row.get('action', '-')} | {_truncate(row.get('detail') or row.get('summary') or '', 80)}"
            for row in data
        )

    if command_key == "accounts.list" and isinstance(data, list):
        if not data:
            return "No Xianyu accounts configured."
        lines = []
        for acc in data:
            flags = ",".join(
                name
                for name, key in (
                    ("reply", "auto_reply"),
                    ("deliver", "auto_delivery"),
                    ("polish", "auto_polish"),
                    ("rate", "auto_rate"),
                    ("relist", "auto_relist"),
                )
                if acc.get(key)
            )
            ws = "WS:UP" if acc.get("ws_connected") else "WS:DOWN"
            err = f" | err={_truncate(acc.get('last_error'), 40)}" if acc.get("last_error") else ""
            lines.append(
                f"[{acc.get('id')}] {acc.get('nickname', '-')} (unb={acc.get('account_id', '-')}) | "
                f"enabled={_fmt_bool(acc.get('enabled'))} | {ws} | cookie={acc.get('cookie_status', '-')} | "
                f"type={acc.get('seller_type', '-')} | auto=[{flags or 'none'}]{err}"
            )
        return "\n".join(lines)

    if command_key == "items.list" and isinstance(data, (list, dict)):
        rows = data if isinstance(data, list) else (data.get("items") or [])
        head = ""
        if isinstance(data, dict):
            summ = data.get("summary") or {}
            head = (
                f"Items page {data.get('page', 1)} (total={data.get('total', len(rows))}) | "
                f"summary={json.dumps(summ, ensure_ascii=False)}\n"
            )
        if not rows:
            return head + "No items found."
        return head + "\n".join(
            f"[{it.get('item_id')}] ({it.get('status', '-')}) ¥{it.get('price_cny', '-')} x{it.get('quantity', 1)} | "
            f"acct={it.get('account_id')} | rule={it.get('product_name') or it.get('product_id') or 'unbound'} | "
            f"want={it.get('want_count', 0)}/view={it.get('view_count', 0)} | {_truncate(it.get('title'), 48)}"
            for it in rows
        )

    if command_key == "publish.categories" and isinstance(data, list):
        if not data:
            return "No categories returned."
        return "\n".join(
            f"{c.get('id')} | [{c.get('group', '-')}] {c.get('name', '-')}" for c in data
        )

    if command_key == "publish.addresses" and isinstance(data, list):
        if not data:
            return "No matching addresses."
        return "\n".join(
            f"{a.get('prov', '')}/{a.get('city', '')}/{a.get('area', '')} | {a.get('name', '-')} (adcode={a.get('adcode', '-')}, loc={a.get('location', '-')})"
            for a in data
        )

    if command_key == "publish.market-search" and isinstance(data, dict):
        head = (
            f"Market '{data.get('keyword', '')}': count={data.get('count', 0)} | "
            f"median=¥{data.get('median_price_cny', '-')} | suggested=¥{data.get('suggested_price_cny', '-')}"
        )
        rows = [head]
        for item in (data.get("items") or [])[:10]:
            if isinstance(item, dict):
                rows.append(
                    f"  - ¥{item.get('price_cny', item.get('price', '-'))} | want={item.get('want_count', item.get('wants', 0))} | {_truncate(item.get('title'), 56)}"
                )
        return "\n".join(rows)

    if command_key == "publish.draft-list" and isinstance(data, list):
        if not data:
            return "No listing drafts."
        return "\n".join(
            f"{'[预发]' if (d.get('is_preset') or d.get('status') == 'preset') else '[draft'} #{d.get('id')}{'' if (d.get('is_preset') or d.get('status') == 'preset') else ']'} ({d.get('status', '-')}) acct={d.get('account_id')} | "
            f"¥{d.get('price_cny', '-')} | item_id={d.get('platform_item_id') or '-'} | {_truncate(d.get('title'), 50)}"
            for d in data
        )

    if command_key == "cards.list" and isinstance(data, list):
        if not data:
            return "No product cards."
        lines = []
        for d in data:
            prod = d.get("product_id")
            rule_str = str(prod) if prod is not None else "手动"
            online_n = len(((d.get("preset_stats") or {}).get("online_item_ids")) or [])
            price = d.get("price_cny", d.get("price", "-"))
            lines.append(
                f"[卡片 #{d.get('id')}] ¥{price} | 规则={rule_str} | 在售={online_n} | {_truncate(d.get('title'), 50)}"
            )
        return "\n".join(lines)

    if command_key == "products.list" and isinstance(data, list):
        if not data:
            return "No delivery products configured."
        return "\n".join(
            f"[{p.get('id')}] {p.get('sku_code', '-')} ({p.get('name', '-')}) | "
            f"mode={p.get('delivery_mode', '-')} | ¥{p.get('default_price_cny', '-')} | "
            f"stock={p.get('stock_available', 0)} avail / {p.get('stock_used', 0)} used | active={_fmt_bool(p.get('active', True))}"
            for p in data
        )

    if command_key == "stock.list" and isinstance(data, dict):
        counts = data.get("counts") or {}
        items = data.get("items") or []
        head = f"Stock counts by product_id: {json.dumps(counts, ensure_ascii=False)}"
        if not items:
            return head + "\n(no inventory rows matched)"
        rows = [head]
        for row in items[:50]:
            state = f"USED({row.get('order_no') or '-'})" if row.get("consumed") else "AVAIL"
            rows.append(
                f"  [{row.get('id')}] prod={row.get('product_id')} | {state} | {row.get('content_masked') or _truncate(row.get('content'), 32)}"
            )
        return "\n".join(rows)

    if command_key == "orders.list" and isinstance(data, (list, dict)):
        rows = data if isinstance(data, list) else (data.get("items") or [])
        head = ""
        if isinstance(data, dict):
            summ = data.get("summary") or {}
            head = (
                f"Orders page {data.get('page', 1)} (total={data.get('total', len(rows))}) | "
                f"summary={json.dumps(summ, ensure_ascii=False)}\n"
            )
        if not rows:
            return head + "No orders found."
        return head + "\n".join(
            f"[#{o.get('id')} {o.get('order_no', '-')}] ({o.get('status', '-')}) ¥{o.get('amount_cny', '-')} x{o.get('quantity', 1)} | "
            f"acct={o.get('account_id')} | fulfill={o.get('fulfillment_status') or 'none'}({o.get('fulfillment_mode') or '-'}) | "
            f"{_truncate(o.get('item_title'), 40)}"
            for o in rows
        )

    if command_key == "messages.list" and isinstance(data, list):
        if not data:
            return "No messages found."
        return "\n".join(
            f"[{m.get('id')}] acct={m.get('account_id')} conv={m.get('conversation_id', '-')} "
            f"{m.get('direction', '-')} ({m.get('sender_id', '-')}): {_truncate(m.get('content'), 70)}"
            for m in data
        )

    if command_key == "chat.conversations" and isinstance(data, dict):
        items = data.get("items") or []
        if not items:
            return "No conversations found."
        return "\n".join(
            f"[{c.get('id')}] acct={c.get('account_id')} ({c.get('role')}) buyer={c.get('buyer_nick') or c.get('buyer_id')} "
            f"unread={c.get('unread_count', 0)} msgs={c.get('message_count', 0)} item={_truncate(c.get('item_title') or c.get('item_id'), 28)} "
            f"| {_truncate(c.get('last_message'), 48)}"
            for c in items
        )

    if command_key == "rules.list" and isinstance(data, list):
        if not data:
            return "No auto-reply rules configured."
        return "\n".join(
            f"[{r.get('id')}] {r.get('name', '-')} | {r.get('match_type', 'contains')}:{r.get('keyword', '')!r} | "
            f"acct={r.get('account_id') or 'ALL'} | enabled={_fmt_bool(r.get('enabled', True))} -> {_truncate(r.get('reply_text'), 48)}"
            for r in data
        )

    if isinstance(data, dict) and data.get("dry_run") is True:
        prefix = "[DRY-RUN PREVIEW] No live Xianyu mutation executed."
        return f"{prefix}\n{json.dumps(data, ensure_ascii=False, indent=2)}"

    return json.dumps(data, ensure_ascii=False, indent=2)


# ---------------------------------------------------------------------------
# Parser construction
# ---------------------------------------------------------------------------


def _build_leaf_common_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(add_help=False)
    p.add_argument("--url", default=argparse.SUPPRESS, help="Server base URL (e.g. http://127.0.0.1:8080)")
    p.add_argument("--nas", action="store_true", default=argparse.SUPPRESS, help="Use XYHUB_NAS_URL / XIANYU_NAS_URL from env")
    p.add_argument("--token", default=argparse.SUPPRESS, help="Bearer API token")
    p.add_argument("--env-file", default=argparse.SUPPRESS, help="Explicit .env file path")
    p.add_argument("--json", action="store_true", default=argparse.SUPPRESS, help="Output raw JSON")
    p.add_argument("--timeout", type=float, default=argparse.SUPPRESS, help="HTTP timeout in seconds")
    p.add_argument("--use-proxy", action="store_true", default=argparse.SUPPRESS, help="Respect HTTP_PROXY even on LAN/localhost")
    return p


def build_parser() -> argparse.ArgumentParser:
    leaf = _build_leaf_common_parser()

    parser = argparse.ArgumentParser(
        prog="xyctl.py",
        description="Universal CLI for Personal Multi-Account Xianyu Manager (REST + MCP).",
    )
    parser.add_argument("--url", default=None, help=f"Server base URL (default: env XYHUB_URL/XIANYU_URL or {DEFAULT_LOCAL_URL})")
    parser.add_argument("--nas", action="store_true", default=False, help="Target XYHUB_NAS_URL / XIANYU_NAS_URL from env")
    parser.add_argument("--token", default=None, help="Bearer API token (default: XIANYU_API_TOKEN or .env API_TOKEN)")
    parser.add_argument("--env-file", default=None, help="Path to .env file")
    parser.add_argument("--json", action="store_true", default=False, help="Emit raw JSON output")
    parser.add_argument("--timeout", type=float, default=30.0, help="HTTP timeout seconds (default: 30)")
    parser.add_argument("--use-proxy", action="store_true", default=False, help="Allow system proxy on LAN/localhost")

    sub = parser.add_subparsers(dest="domain", required=True)

    # status / dashboard / audit-logs
    p_status = sub.add_parser("status", parents=[leaf], help="Check service health & online account count")
    p_status.set_defaults(cmd_key="status")

    p_dash = sub.add_parser("dashboard", parents=[leaf], help="Show full shop dashboard metrics & alerts")
    p_dash.set_defaults(cmd_key="dashboard")

    p_audit = sub.add_parser("audit-logs", parents=[leaf], help="List recent audit log entries")
    p_audit.add_argument("--limit", type=int, default=50, help="Max entries to fetch (default: 50)")
    p_audit.set_defaults(cmd_key="audit-logs")

    # settings
    p_settings = sub.add_parser("settings", help="Read or update global settings & notifications")
    s_settings = p_settings.add_subparsers(dest="action", required=True)

    ps_get = s_settings.add_parser("get", parents=[leaf], help="Get current system settings")
    ps_get.set_defaults(cmd_key="settings.get")

    ps_set = s_settings.add_parser("set", parents=[leaf], help="Update system settings")
    ps_set.add_argument("--automation", type=_parse_bool, default=None, help="Global automation switch (on/off)")
    ps_set.add_argument("--ai-base-url", default=None)
    ps_set.add_argument("--ai-api-key", default=None)
    ps_set.add_argument("--ai-model", default=None)
    ps_set.add_argument("--amap-key", default=None)
    ps_set.add_argument("--wecom-bot-id", default=None)
    ps_set.add_argument("--wecom-secret", default=None)
    ps_set.add_argument("--wecom-chat-ids", action="append", default=None, help="Comma-separated WeCom chat IDs")
    ps_set.add_argument("--webhook-url", default=None)
    ps_set.add_argument("--notify-events", action="append", default=None, help="Comma-separated event names")
    ps_set.add_argument("--rate-text", default=None)
    ps_set.add_argument("--polish-hour", type=int, default=None)
    ps_set.add_argument("--regenerate-token", action="store_true", default=False)
    ps_set.add_argument("--data", default=None, help="Raw JSON object patch")
    ps_set.set_defaults(cmd_key="settings.set")

    ps_notify = s_settings.add_parser("test-notify", parents=[leaf], help="Send a test notification")
    ps_notify.add_argument("--message", default="xyctl test notification", help="Custom test message")
    ps_notify.set_defaults(cmd_key="settings.test-notify")

    # accounts
    p_accounts = sub.add_parser("accounts", help="Manage Xianyu seller accounts, cookies & QR login")
    s_accounts = p_accounts.add_subparsers(dest="action", required=True)

    pa_list = s_accounts.add_parser("list", parents=[leaf], help="List all Xianyu accounts")
    pa_list.set_defaults(cmd_key="accounts.list")

    pa_add = s_accounts.add_parser("add", parents=[leaf], help="Add a Xianyu account via cookie")
    pa_add.add_argument("--nickname", required=True, help="Display nickname for this account")
    pa_add.add_argument("--cookie", default=None, help="Raw Xianyu cookie string")
    pa_add.add_argument("--cookie-file", default=None, help="File containing raw Xianyu cookie string")
    pa_add.set_defaults(cmd_key="accounts.add")

    pa_cookie = s_accounts.add_parser("update-cookie", parents=[leaf], help="Replace cookie on existing account")
    pa_cookie.add_argument("account_id", type=int, help="Database account ID")
    pa_cookie.add_argument("--cookie", default=None, help="New raw cookie string")
    pa_cookie.add_argument("--cookie-file", default=None, help="File containing new cookie string")
    pa_cookie.add_argument("--nickname", default=None, help="Optional updated nickname")
    pa_cookie.set_defaults(cmd_key="accounts.update-cookie")

    pa_toggle = s_accounts.add_parser("toggle", parents=[leaf], help="Toggle per-account switches or nickname")
    pa_toggle.add_argument("account_id", type=int, help="Database account ID")
    pa_toggle.add_argument("--nickname", default=None)
    pa_toggle.add_argument("--enabled", type=_parse_bool, default=None, help="Master account switch (on/off)")
    pa_toggle.add_argument("--enable", action="store_true", default=False, help="Shortcut for --enabled on")
    pa_toggle.add_argument("--disable", action="store_true", default=False, help="Shortcut for --enabled off")
    pa_toggle.add_argument("--auto-reply", type=_parse_bool, default=None)
    pa_toggle.add_argument("--auto-delivery", type=_parse_bool, default=None)
    pa_toggle.add_argument("--auto-polish", type=_parse_bool, default=None)
    pa_toggle.add_argument("--auto-rate", type=_parse_bool, default=None)
    pa_toggle.add_argument("--auto-relist", type=_parse_bool, default=None)
    pa_toggle.set_defaults(cmd_key="accounts.toggle")

    pa_verify = s_accounts.add_parser("verify", parents=[leaf], help="Verify live cookie health & seller capability")
    pa_verify.add_argument("account_id", type=int, help="Database account ID")
    pa_verify.set_defaults(cmd_key="accounts.verify")

    pa_del = s_accounts.add_parser("delete", parents=[leaf], help="Delete an account from local DB")
    pa_del.add_argument("account_id", type=int, help="Database account ID")
    pa_del.set_defaults(cmd_key="accounts.delete")

    pa_qrs = s_accounts.add_parser("qr-start", parents=[leaf], help="Start Passport QR-code login session")
    pa_qrs.set_defaults(cmd_key="accounts.qr-start")

    pa_qrp = s_accounts.add_parser("qr-poll", parents=[leaf], help="Poll QR-code login session status")
    pa_qrp.add_argument("session_id", help="QR session_id returned by qr-start")
    pa_qrp.set_defaults(cmd_key="accounts.qr-poll")

    pa_sync = s_accounts.add_parser("sync", parents=[leaf], help="Trigger async full history sync (items + orders, import-only)")
    pa_sync.add_argument("account_id", type=int, help="Database account ID")
    pa_sync.add_argument("--scope", choices=["all", "items", "orders"], default="all")
    pa_sync.add_argument("--mode", choices=["full", "incremental"], default="full")
    pa_sync.add_argument("--force", action="store_true", default=False)
    pa_sync.set_defaults(cmd_key="accounts.sync")

    pa_sstat = s_accounts.add_parser("sync-status", parents=[leaf], help="Query per-account or global sync status")
    pa_sstat.add_argument("account_id", nargs="?", type=int, default=None, help="Optional database account ID")
    pa_sstat.set_defaults(cmd_key="accounts.sync-status")

    # items
    p_items = sub.add_parser("items", help="Sync, list, shelve, unshelve, edit, polish, or bind Xianyu items")
    s_items = p_items.add_subparsers(dest="action", required=True)

    pi_list = s_items.add_parser("list", parents=[leaf], help="List synced online/offline/sold/draft items")
    pi_list.add_argument("--account-id", type=int, default=None)
    pi_list.add_argument("--status", choices=["all", "online", "offline", "sold", "draft"], default=None)
    pi_list.add_argument("--keyword", default=None)
    pi_list.add_argument("--unbound-only", action="store_true", default=False)
    pi_list.add_argument("--page", type=int, default=None)
    pi_list.add_argument("--page-size", type=int, default=None)
    pi_list.set_defaults(cmd_key="items.list")

    pi_sync = s_items.add_parser("sync", parents=[leaf], help="Sync live items from Xianyu into local DB")
    pi_sync.add_argument("account_id_pos", nargs="?", type=int, default=None, help="Database account ID")
    pi_sync.add_argument("--account-id", dest="account_id_opt", type=int, default=None, help="Database account ID")
    pi_sync.add_argument("--status", choices=["all", "online", "offline", "sold", "draft"], default="all")
    pi_sync.set_defaults(cmd_key="items.sync")

    for act_name, help_txt in (
        ("shelve", "Put an offline item back on sale (上架)"),
        ("unshelve", "Take an online item off sale (下架)"),
        ("polish", "Polish an online item (擦亮)"),
        ("delete", "Delete an item"),
    ):
        px = s_items.add_parser(act_name, parents=[leaf], help=help_txt)
        px.add_argument("item_id", help="Platform item_id")
        px.add_argument("--account-id", type=int, default=None)
        px.set_defaults(cmd_key=f"items.{act_name}")

    pi_edit = s_items.add_parser("edit", parents=[leaf], help="Edit live item price/stock/title/desc (supports --dry-run)")
    pi_edit.add_argument("item_id", help="Platform item_id")
    pi_edit.add_argument("--account-id", type=int, default=None)
    pi_edit.add_argument("--price", "--price-cny", dest="price_cny", type=float, default=None, help="New price in CNY")
    pi_edit.add_argument("--quantity", type=int, default=None, help="New stock quantity")
    pi_edit.add_argument("--title", default=None, help="New item title (<=30 chars recommended)")
    pi_edit.add_argument("--description", "--desc", dest="description", default=None, help="New item description")
    pi_edit.add_argument("--images", default=None, help="Comma-separated uploaded media paths/URLs (max 9)")
    pi_edit.add_argument("--dry-run", action="store_true", default=False, help="Preview diff without mutating Xianyu")
    pi_edit.set_defaults(cmd_key="items.edit")

    pi_bind = s_items.add_parser("bind", parents=[leaf], help="Bind or unbind an item to a delivery product rule")
    pi_bind.add_argument("item_id", help="Platform item_id")
    bind_grp = pi_bind.add_mutually_exclusive_group(required=True)
    bind_grp.add_argument("--product-id", type=int, default=None, help="Delivery product ID to bind")
    bind_grp.add_argument("--unbind", action="store_true", default=False, help="Clear product binding")
    pi_bind.add_argument("--account-id", type=int, default=None)
    pi_bind.set_defaults(cmd_key="items.bind")

    # publish
    p_pub = sub.add_parser("publish", help="Media upload, categories, POI addresses, AI copy, market search & publishing")
    s_pub = p_pub.add_subparsers(dest="action", required=True)

    pp_up = s_pub.add_parser("upload-media", parents=[leaf], help="Upload cover image (PNG/JPG/WEBP) or MP4 video")
    pp_up.add_argument("file", help="Local image or MP4 file path")
    pp_up.set_defaults(cmd_key="publish.upload-media")

    pp_cat = s_pub.add_parser("categories", parents=[leaf], help="List preset Xianyu categories")
    pp_cat.set_defaults(cmd_key="publish.categories")

    pp_addr = s_pub.add_parser("addresses", parents=[leaf], help="Search shipping POI addresses via Amap")
    pp_addr.add_argument("keyword", help="City / district / POI keyword")
    pp_addr.add_argument("--account-id", type=int, default=None)
    pp_addr.set_defaults(cmd_key="publish.addresses")

    pp_ai = s_pub.add_parser("ai-copy", parents=[leaf], help="Generate Xianyu title & description via configured LLM")
    pp_ai.add_argument("keyword", help="Item topic / product keyword")
    pp_ai.add_argument("--notes", default=None, help="Extra selling points or notes")
    pp_ai.add_argument("--price", "--price-cny", dest="price_cny", type=float, default=None)
    pp_ai.set_defaults(cmd_key="publish.ai-copy")

    pp_mkt = s_pub.add_parser("market-search", parents=[leaf], help="Search competitor prices & want counts on Xianyu")
    pp_mkt.add_argument("keyword", help="Search keyword")
    pp_mkt.add_argument("--account-id", type=int, default=None)
    pp_mkt.set_defaults(cmd_key="publish.market-search")

    pp_dlist = s_pub.add_parser("draft-list", parents=[leaf], help="List local listing drafts")
    pp_dlist.set_defaults(cmd_key="publish.draft-list")

    pp_dcreate = s_pub.add_parser("draft-create", parents=[leaf], help="Create a local listing draft")
    pp_dcreate.add_argument("--account-id", type=int, required=True)
    pp_dcreate.add_argument("--product-id", type=int, default=None)
    pp_dcreate.add_argument("--title", required=True)
    pp_dcreate.add_argument("--description", "--desc", dest="description", required=True)
    pp_dcreate.add_argument("--price", "--price-cny", dest="price_cny", type=float, required=True)
    pp_dcreate.add_argument("--quantity", type=int, default=1)
    pp_dcreate.add_argument("--category-id", default="")
    pp_dcreate.add_argument("--address", default=None, help="JSON object or 'Prov/City/Area'")
    pp_dcreate.add_argument("--image", action="append", default=None, help="Uploaded image path (repeatable)")
    pp_dcreate.add_argument("--images", action="append", default=None, help="Comma-separated uploaded image paths")
    pp_dcreate.add_argument("--video", default=None, help="Optional uploaded MP4 video path")
    pp_dcreate.add_argument("--preset", action="store_true", default=False, help="Save as reusable pre-launch preset product")
    pp_dcreate.set_defaults(cmd_key="publish.draft-create")

    pp_dupdate = s_pub.add_parser("draft-update", parents=[leaf], help="Update a local listing draft")
    pp_dupdate.add_argument("listing_id", type=int)
    pp_dupdate.add_argument("--product-id", type=int, default=None)
    pp_dupdate.add_argument("--title", default=None)
    pp_dupdate.add_argument("--description", "--desc", dest="description", default=None)
    pp_dupdate.add_argument("--price", "--price-cny", dest="price_cny", type=float, default=None)
    pp_dupdate.add_argument("--quantity", type=int, default=None)
    pp_dupdate.add_argument("--category-id", default=None)
    pp_dupdate.add_argument("--address", default=None)
    pp_dupdate.add_argument("--image", action="append", default=None)
    pp_dupdate.add_argument("--images", action="append", default=None)
    pp_dupdate.add_argument("--video", default=None)
    pp_dupdate.add_argument("--preset", choices=["on", "off"], default=None, help="Toggle pre-launch preset mode")
    pp_dupdate.set_defaults(cmd_key="publish.draft-update")

    pp_ddel = s_pub.add_parser("draft-delete", parents=[leaf], help="Delete a local listing draft")
    pp_ddel.add_argument("listing_id", type=int)
    pp_ddel.set_defaults(cmd_key="publish.draft-delete")

    pp_app = s_pub.add_parser("approve", parents=[leaf], help="Mark a listing draft as approved")
    pp_app.add_argument("listing_id", type=int)
    pp_app.set_defaults(cmd_key="publish.approve")

    pp_run = s_pub.add_parser("run", parents=[leaf], help="Publish a listing draft or preset to Xianyu (supports --dry-run)")
    pp_run.add_argument("listing_id", type=int)
    pp_run.add_argument("--dry-run", action="store_true", default=False, help="Preview publish payload without going live")
    pp_run.add_argument("--account-id", type=int, default=None, help="Override target account when publishing a preset")
    pp_run.add_argument("--allow-duplicate", action="store_true", default=False, help="Allow publishing preset even if online item exists")
    pp_run.set_defaults(cmd_key="publish.run")

    # cards (reusable product cards / 商品卡片)
    p_cards = sub.add_parser("cards", help="Manage reusable product cards (商品卡片) & one-click publish")
    s_cards = p_cards.add_subparsers(dest="action", required=True)

    pca_list = s_cards.add_parser("list", parents=[leaf], help="List reusable product cards")
    pca_list.set_defaults(cmd_key="cards.list")

    pca_create = s_cards.add_parser("create", parents=[leaf], help="Create a reusable product card (is_preset=true)")
    pca_create.add_argument("--account-id", type=int, required=True)
    pca_create.add_argument("--product-id", type=int, default=None, help="Optional delivery product rule ID")
    pca_create.add_argument("--title", required=True)
    pca_create.add_argument("--description", "--desc", dest="description", required=True)
    pca_create.add_argument("--price", "--price-cny", dest="price_cny", type=float, required=True)
    pca_create.add_argument("--quantity", type=int, default=1)
    pca_create.add_argument("--category-id", default="")
    pca_create.add_argument("--address", default=None, help="JSON object or 'Prov/City/Area'")
    pca_create.add_argument("--image", action="append", default=None, help="Uploaded image path (repeatable)")
    pca_create.add_argument("--images", action="append", default=None, help="Comma-separated uploaded image paths")
    pca_create.add_argument("--video", default=None, help="Optional uploaded MP4 video path")
    pca_create.set_defaults(cmd_key="cards.create")

    pca_upd = s_cards.add_parser("update", parents=[leaf], help="Update a product card")
    pca_upd.add_argument("card_id", type=int)
    pca_upd.add_argument("--product-id", type=int, default=None)
    pca_upd.add_argument("--title", default=None)
    pca_upd.add_argument("--description", "--desc", dest="description", default=None)
    pca_upd.add_argument("--price", "--price-cny", dest="price_cny", type=float, default=None)
    pca_upd.add_argument("--quantity", type=int, default=None)
    pca_upd.add_argument("--category-id", default=None)
    pca_upd.add_argument("--address", default=None)
    pca_upd.add_argument("--image", action="append", default=None)
    pca_upd.add_argument("--images", action="append", default=None)
    pca_upd.add_argument("--video", default=None)
    pca_upd.set_defaults(cmd_key="cards.update")

    pca_del = s_cards.add_parser("delete", parents=[leaf], help="Delete a product card")
    pca_del.add_argument("card_id", type=int)
    pca_del.set_defaults(cmd_key="cards.delete")

    pca_pub = s_cards.add_parser("publish", parents=[leaf], help="Clone & publish a product card to Xianyu (supports --dry-run)")
    pca_pub.add_argument("card_id", type=int)
    pca_pub.add_argument("--dry-run", action="store_true", default=False, help="Preview publish payload without going live")
    pca_pub.add_argument("--account-id", type=int, default=None, help="Override target account when publishing")
    pca_pub.add_argument("--allow-duplicate", action="store_true", default=False, help="Allow publishing even if online item exists")
    pca_pub.set_defaults(cmd_key="cards.publish")

    # products
    p_prod = sub.add_parser("products", help="Manage generic delivery rules (text / stock / webhook)")
    s_prod = p_prod.add_subparsers(dest="action", required=True)

    ppr_list = s_prod.add_parser("list", parents=[leaf], help="List delivery products & stock counts")
    ppr_list.set_defaults(cmd_key="products.list")

    def _add_product_flags(sp: argparse.ArgumentParser, *, for_create: bool) -> None:
        sp.add_argument("--sku-code", required=for_create, default=None)
        sp.add_argument("--name", required=for_create, default=None)
        sp.add_argument("--price", "--default-price", dest="default_price_cny", type=float, default=0.0 if for_create else None)
        sp.add_argument("--mode", "--delivery-mode", dest="delivery_mode", choices=["text", "stock", "webhook", "supplier"], default="stock" if for_create else None)
        sp.add_argument("--template", "--delivery-template", dest="delivery_template", default="" if for_create else None)
        sp.add_argument("--keywords", action="append", default=None, help="Comma-separated title keywords for auto-binding")
        sp.add_argument("--webhook-url", default=None)
        sp.add_argument("--webhook-method", choices=["POST", "GET"], default=None)
        sp.add_argument("--webhook-headers", default=None, help="JSON object of custom HTTP headers")
        sp.add_argument("--webhook-body", dest="webhook_body_template", default=None)
        sp.add_argument("--webhook-field", dest="webhook_response_field", default=None)
        sp.add_argument("--webhook-timeout", dest="webhook_timeout_sec", type=int, default=None)
        sp.add_argument("--supplier-id", type=int, default=None, help="supplier mode: Supplier ID (see `suppliers list`)")
        sp.add_argument("--upstream-sku", default=None, help="supplier mode: upstream product ID/SKU")
        sp.add_argument("--supplier-params", dest="supplier_params", default=None, help="JSON object of extra upstream params")
        sp.add_argument("--margin-guard", type=_parse_bool, default=None, help="cost-inversion circuit breaker (default true)")
        sp.add_argument("--min-profit", dest="min_profit_cny", type=float, default=None, help="block when cost > amount - this")
        sp.add_argument("--max-cost", dest="max_cost_cny", type=float, default=None, help="absolute upstream cost cap (CNY)")
        sp.add_argument("--low-stock-alert", type=int, default=None)
        sp.add_argument("--auto-relist", type=_parse_bool, default=None)
        sp.add_argument("--active", type=_parse_bool, default=None)
        sp.add_argument("--data", default=None, help="Raw JSON object override")

    ppr_create = s_prod.add_parser("create", parents=[leaf], help="Create a delivery product rule")
    _add_product_flags(ppr_create, for_create=True)
    ppr_create.set_defaults(cmd_key="products.create")

    ppr_upd = s_prod.add_parser("update", parents=[leaf], help="Update an existing delivery product rule")
    ppr_upd.add_argument("product_id", type=int)
    _add_product_flags(ppr_upd, for_create=False)
    ppr_upd.set_defaults(cmd_key="products.update")

    ppr_del = s_prod.add_parser("delete", parents=[leaf], help="Delete a delivery product rule")
    ppr_del.add_argument("product_id", type=int)
    ppr_del.set_defaults(cmd_key="products.delete")

    ppr_test = s_prod.add_parser("test-webhook", parents=[leaf], help="Test external webhook supplier endpoint")
    ppr_test.add_argument("product_id", type=int)
    ppr_test.set_defaults(cmd_key="products.test-webhook")

    ppr_tdel = s_prod.add_parser(
        "test-delivery",
        parents=[leaf],
        help="Zero-spend dry-run of a rule's delivery (any mode; supplier mode checks live price/stock/margin, never buys)",
    )
    ppr_tdel.add_argument("product_id", type=int)
    ppr_tdel.add_argument("--amount", type=float, default=None, help="Assumed order amount in CNY (default: rule price)")
    ppr_tdel.set_defaults(cmd_key="products.test-delivery")

    # suppliers (built-in generic supplier system)
    p_sup = sub.add_parser("suppliers", help="Manage upstream suppliers (generic_http adapter)")
    s_sup = p_sup.add_subparsers(dest="action", required=True)

    psu_list = s_sup.add_parser("list", parents=[leaf], help="List suppliers (api key never shown, only has_key)")
    psu_list.set_defaults(cmd_key="suppliers.list")
    psu_ad = s_sup.add_parser("adapters", parents=[leaf], help="List adapter presets with config schema/examples")
    psu_ad.set_defaults(cmd_key="suppliers.adapters")
    psu_get = s_sup.add_parser("get", parents=[leaf], help="Show one supplier")
    psu_get.add_argument("supplier_id", type=int)
    psu_get.set_defaults(cmd_key="suppliers.get")

    def _add_supplier_flags(sp: argparse.ArgumentParser, *, for_create: bool) -> None:
        sp.add_argument("--name", required=for_create, default=None)
        if for_create:
            sp.add_argument("--adapter", choices=["generic_http"], default="generic_http")
        sp.add_argument("--base-url", default=None, help="Upstream API base URL")
        sp.add_argument("--api-key", default=None, help="Secret; prefer --api-key-env/--api-key-file to avoid shell history")
        sp.add_argument("--api-key-env", default=None, help="Name of env var holding the API key")
        sp.add_argument("--api-key-file", default=None, help="File whose first line is the API key")
        sp.add_argument("--config", default=None, help="Adapter config JSON object (see `suppliers adapters`)")
        sp.add_argument("--config-file", default=None, help="Path to adapter config JSON file")
        sp.add_argument("--enabled", type=_parse_bool, default=None)

    psu_create = s_sup.add_parser("create", parents=[leaf], help="Create a supplier")
    _add_supplier_flags(psu_create, for_create=True)
    psu_create.set_defaults(cmd_key="suppliers.create")
    psu_upd = s_sup.add_parser("update", parents=[leaf], help="Update a supplier (key kept unless provided)")
    psu_upd.add_argument("supplier_id", type=int)
    _add_supplier_flags(psu_upd, for_create=False)
    psu_upd.add_argument("--clear-api-key", action="store_true", default=False)
    psu_upd.set_defaults(cmd_key="suppliers.update")
    psu_del = s_sup.add_parser("delete", parents=[leaf], help="Delete a supplier")
    psu_del.add_argument("supplier_id", type=int)
    psu_del.add_argument("--force", action="store_true", default=False, help="Unbind & deactivate rules still using it")
    psu_del.set_defaults(cmd_key="suppliers.delete")
    psu_test = s_sup.add_parser("test", parents=[leaf], help="Read-only connectivity + balance check (spends nothing)")
    psu_test.add_argument("supplier_id", type=int)
    psu_test.set_defaults(cmd_key="suppliers.test")
    psu_cat = s_sup.add_parser("catalog", parents=[leaf], help="List upstream products with price/stock (if supported)")
    psu_cat.add_argument("supplier_id", type=int)
    psu_cat.add_argument("--q", default="", help="Filter by name/sku")
    psu_cat.add_argument("--limit", type=int, default=100)
    psu_cat.add_argument("--refresh", action="store_true", default=False)
    psu_cat.set_defaults(cmd_key="suppliers.catalog")

    # stock
    p_stock = sub.add_parser("stock", help="Manage local FIFO card/code inventory")
    s_stock = p_stock.add_subparsers(dest="action", required=True)

    pst_list = s_stock.add_parser("list", parents=[leaf], help="List card stock counts & masked entries")
    pst_list.add_argument("--product-id", type=int, default=None)
    pst_list.add_argument("--consumed", type=_parse_bool, default=None)
    pst_list.set_defaults(cmd_key="stock.list")

    pst_add = s_stock.add_parser("add", parents=[leaf], help="Append deduplicated card lines from file or CLI")
    pst_add.add_argument("--product-id", type=int, required=True)
    pst_add.add_argument("--file", default=None, help="Text file with 1 card/code per line")
    pst_add.add_argument("--lines", nargs="+", default=None, help="One or more card strings (or newline-delimited string)")
    pst_add.add_argument("--stdin", action="store_true", default=False, help="Read card lines from stdin")
    pst_add.set_defaults(cmd_key="stock.add")

    pst_del = s_stock.add_parser("delete", parents=[leaf], help="Delete an inventory row by ID")
    pst_del.add_argument("inventory_id", type=int)
    pst_del.set_defaults(cmd_key="stock.delete")

    # orders
    p_orders = sub.add_parser("orders", help="List, detail, summary, sync, history-sync, fulfill, or ship orders")
    s_orders = p_orders.add_subparsers(dest="action", required=True)

    po_list = s_orders.add_parser("list", parents=[leaf], help="List orders & fulfillment status (supports filters & pagination)")
    po_list.add_argument("--account-id", type=int, default=None)
    po_list.add_argument("--status", default=None)
    po_list.add_argument("--q", default=None, help="Keyword (order_no / buyer / title / item_id)")
    po_list.add_argument("--date-from", default=None, help="Start date YYYY-MM-DD (Asia/Shanghai)")
    po_list.add_argument("--date-to", default=None, help="End date YYYY-MM-DD (Asia/Shanghai)")
    po_list.add_argument("--sort", choices=["created_at", "paid_at", "amount"], default=None)
    po_list.add_argument("--order", choices=["asc", "desc"], default=None)
    po_list.add_argument("--page", type=int, default=None)
    po_list.add_argument("--page-size", type=int, default=None)
    po_list.add_argument("--limit", type=int, default=100)
    po_list.set_defaults(cmd_key="orders.list")

    po_det = s_orders.add_parser("detail", parents=[leaf], help="Show full order detail & fulfillment content")
    po_det.add_argument("order_id", type=int, help="Local database order ID")
    po_det.set_defaults(cmd_key="orders.detail")

    po_sum = s_orders.add_parser("summary", parents=[leaf], help="Show order counts grouped by status")
    po_sum.add_argument("--account-id", type=int, default=None)
    po_sum.add_argument("--q", default=None)
    po_sum.add_argument("--date-from", default=None)
    po_sum.add_argument("--date-to", default=None)
    po_sum.set_defaults(cmd_key="orders.summary")

    po_sync = s_orders.add_parser("sync", parents=[leaf], help="Poll seller orders from Xianyu")
    po_sync.add_argument("--account-id", type=int, default=None)
    po_sync.add_argument("--mode", choices=["incremental", "full"], default=None)
    po_sync.set_defaults(cmd_key="orders.sync")

    po_hsync = s_orders.add_parser("history-sync", parents=[leaf], help="Start async full historical order import (import-only)")
    po_hsync.add_argument("--account-id", type=int, default=None)
    po_hsync.add_argument("--mode", choices=["full", "incremental"], default="full")
    po_hsync.add_argument("--force", action="store_true", default=False)
    po_hsync.set_defaults(cmd_key="orders.history-sync")

    po_sstat = s_orders.add_parser("sync-status", parents=[leaf], help="Query historical order sync progress")
    po_sstat.add_argument("--account-id", type=int, default=None)
    po_sstat.set_defaults(cmd_key="orders.sync-status")

    po_ful = s_orders.add_parser("fulfill", parents=[leaf], help="Trigger fulfillment on an order (supports --dry-run)")
    po_ful.add_argument("order_id", type=int, help="Local database order ID")
    po_ful.add_argument("--dry-run", action="store_true", default=False, help="Preview delivery without consuming stock/webhook")
    po_ful.add_argument("--force-retry", action="store_true", default=False, help="Retry failed fulfillment")
    po_ful.set_defaults(cmd_key="orders.fulfill")

    po_ship = s_orders.add_parser("ship", parents=[leaf], help="Confirm virtual shipment (consign.dummy, supports --dry-run)")
    po_ship.add_argument("order_id", type=int, help="Local database order ID")
    po_ship.add_argument("--dry-run", action="store_true", default=False, help="Preview shipment check without mutating Xianyu")
    po_ship.set_defaults(cmd_key="orders.ship")

    # messages
    p_msgs = sub.add_parser("messages", help="Inspect buyer chat messages & send manual replies")
    s_msgs = p_msgs.add_subparsers(dest="action", required=True)

    pm_list = s_msgs.add_parser("list", parents=[leaf], help="List recent chat messages")
    pm_list.add_argument("--account-id", type=int, default=None)
    pm_list.add_argument("--conversation-id", default=None)
    pm_list.add_argument("--limit", type=int, default=200)
    pm_list.set_defaults(cmd_key="messages.list")

    pm_send = s_msgs.add_parser("send", parents=[leaf], help="Send chat message to buyer (supports --dry-run)")
    pm_send.add_argument("--account-id", type=int, required=True)
    pm_send.add_argument("--conversation-id", required=True)
    pm_send.add_argument("--receiver-id", required=True)
    pm_send.add_argument("--content", required=True)
    pm_send.add_argument("--dry-run", action="store_true", default=False, help="Preview outgoing message without sending")
    pm_send.set_defaults(cmd_key="messages.send")

    # chat (buyer conversations, paged history & sync jobs)
    p_chat = sub.add_parser("chat", help="Manage buyer conversations, paged chat history, sync & replies")
    s_chat = p_chat.add_subparsers(dest="action", required=True)

    pc_convs = s_chat.add_parser("conversations", parents=[leaf], help="List buyer/seller IM conversations")
    pc_convs.add_argument("--account-id", type=int, default=None)
    pc_convs.add_argument("--role", choices=["seller", "buyer"], default=None)
    pc_convs.add_argument("--q", default="", help="Search buyer/item/order/message")
    pc_convs.add_argument("--unread-only", action="store_true", default=False)
    pc_convs.add_argument("--limit", type=int, default=30)
    pc_convs.add_argument("--offset", type=int, default=0)
    pc_convs.set_defaults(cmd_key="chat.conversations")

    pc_thread = s_chat.add_parser("thread", parents=[leaf], help="Fetch paged messages for a conversation")
    pc_thread.add_argument("conv_id", help="Local conversation ID or platform sessionId")
    pc_thread.add_argument("--before", type=int, default=None, help="Older-than cursor (message ID)")
    pc_thread.add_argument("--limit", type=int, default=50)
    pc_thread.set_defaults(cmd_key="chat.thread")

    pc_sync = s_chat.add_parser("sync", parents=[leaf], help="Start chat history import or incremental sync")
    pc_sync.add_argument("--account-id", type=int, default=None)
    pc_sync.add_argument("--mode", choices=["history", "incremental"], default="history")
    pc_sync.set_defaults(cmd_key="chat.sync")

    pc_status = s_chat.add_parser("sync-status", parents=[leaf], help="Check chat sync progress/status")
    pc_status.add_argument("--account-id", type=int, default=None)
    pc_status.set_defaults(cmd_key="chat.sync_status")

    pc_reply = s_chat.add_parser("reply", parents=[leaf], help="Reply to a buyer conversation (supports --dry-run)")
    pc_reply.add_argument("conv_id", help="Local conversation ID or platform sessionId")
    pc_reply.add_argument("--content", required=True)
    pc_reply.add_argument("--dry-run", action="store_true", default=False, help="Preview reply without sending")
    pc_reply.set_defaults(cmd_key="chat.reply")

    pc_read = s_chat.add_parser("read", parents=[leaf], help="Mark conversation (or --all) read locally")
    pc_read.add_argument("conv_id", nargs="?", default=None, help="Conversation ID (omit with --all)")
    pc_read.add_argument("--account-id", type=int, default=None)
    pc_read.add_argument("--all", action="store_true", default=False)
    pc_read.set_defaults(cmd_key="chat.read")

    # rules
    p_rules = sub.add_parser("rules", help="Manage keyword/regex auto-reply rules")
    s_rules = p_rules.add_subparsers(dest="action", required=True)

    pr_list = s_rules.add_parser("list", parents=[leaf], help="List auto-reply rules")
    pr_list.set_defaults(cmd_key="rules.list")

    pr_create = s_rules.add_parser("create", parents=[leaf], help="Create an auto-reply rule")
    pr_create.add_argument("--name", required=True)
    pr_create.add_argument("--keyword", required=True)
    pr_create.add_argument("--reply-text", required=True)
    pr_create.add_argument("--match-type", choices=["contains", "exact", "regex"], default="contains")
    pr_create.add_argument("--account-id", type=int, default=None, help="Limit rule to specific account ID (default: global)")
    pr_create.add_argument("--item-id", default="", help="Optional platform item_id filter")
    pr_create.add_argument("--enabled", type=_parse_bool, default=True)
    pr_create.set_defaults(cmd_key="rules.create")

    pr_upd = s_rules.add_parser("update", parents=[leaf], help="Update an auto-reply rule")
    pr_upd.add_argument("rule_id", type=int)
    pr_upd.add_argument("--name", default=None)
    pr_upd.add_argument("--keyword", default=None)
    pr_upd.add_argument("--reply-text", default=None)
    pr_upd.add_argument("--match-type", choices=["contains", "exact", "regex"], default=None)
    pr_upd.add_argument("--account-id", type=int, default=None)
    pr_upd.add_argument("--item-id", default=None)
    pr_upd.add_argument("--global-scope", action="store_true", default=False, help="Reset account_id to null (global)")
    pr_upd.add_argument("--enabled", type=_parse_bool, default=None)
    pr_upd.set_defaults(cmd_key="rules.update")

    pr_del = s_rules.add_parser("delete", parents=[leaf], help="Delete an auto-reply rule")
    pr_del.add_argument("rule_id", type=int)
    pr_del.set_defaults(cmd_key="rules.delete")

    # mcp helper (direct JSON-RPC inspection/call against /mcp)
    p_mcp = sub.add_parser("mcp", help="Inspect or invoke built-in Streamable HTTP /mcp tools directly")
    s_mcp = p_mcp.add_subparsers(dest="action", required=True)

    pmcp_tools = s_mcp.add_parser("tools", parents=[leaf], help="List tools exposed by POST /mcp")
    pmcp_tools.set_defaults(cmd_key="mcp.tools")

    pmcp_call = s_mcp.add_parser("call", parents=[leaf], help="Invoke an MCP tool via JSON-RPC tools/call")
    pmcp_call.add_argument("tool_name", help="MCP tool name")
    pmcp_call.add_argument("--args", default="{}", help="JSON object of tool arguments")
    pmcp_call.set_defaults(cmd_key="mcp.call")

    # setup-mcp
    p_setup = sub.add_parser(
        "setup-mcp",
        parents=[leaf],
        help="Print or safely merge xianyu-personal Streamable HTTP MCP config for Antigravity",
    )
    mode_grp = p_setup.add_mutually_exclusive_group()
    mode_grp.add_argument("--print", dest="print_only", action="store_true", default=False, help="Print mcp_config.json snippet (default)")
    mode_grp.add_argument(
        "--apply-antigravity",
        action="store_true",
        default=False,
        help="Safely merge into ~/.gemini/antigravity/mcp_config.json",
    )
    p_setup.add_argument("--server-name", default=DEFAULT_MCP_SERVER_NAME, help=f"MCP server key (default: {DEFAULT_MCP_SERVER_NAME})")
    p_setup.add_argument(
        "--config-path",
        default=str(DEFAULT_ANTIGRAVITY_MCP_PATH),
        help="Target mcp_config.json path when --apply-antigravity is set",
    )
    p_setup.set_defaults(cmd_key="setup-mcp")

    # setup-skill
    p_skill = sub.add_parser(
        "setup-skill",
        parents=[leaf],
        help="Print copy-paste setup guide for local subscription Agents (Gemini CLI / Claude Code / Antigravity / Codex)",
    )
    p_skill.set_defaults(cmd_key="setup-skill")

    return parser


# ---------------------------------------------------------------------------
# Command execution dispatch
# ---------------------------------------------------------------------------


def _read_secret_arg(args: argparse.Namespace) -> str:
    """API key from --api-key-env / --api-key-file / --api-key (never echoed)."""
    env_name = getattr(args, "api_key_env", None)
    if env_name:
        val = os.environ.get(env_name, "").strip()
        if not val:
            raise CLIError(f"Environment variable {env_name} is empty or unset.", exit_code=2)
        return val
    fpath = getattr(args, "api_key_file", None)
    if fpath:
        p = Path(fpath).expanduser()
        if not p.is_file():
            raise CLIError(f"API key file not found: {p}", exit_code=2)
        lines = p.read_text(encoding="utf-8").strip().splitlines()
        return lines[0].strip() if lines else ""
    return (getattr(args, "api_key", None) or "").strip()


def _build_product_payload(args: argparse.Namespace, *, for_create: bool) -> dict[str, Any]:
    body: dict[str, Any] = {}
    if getattr(args, "data", None):
        body.update(_parse_json_object(args.data, "--data"))
    fields = (
        "sku_code",
        "name",
        "default_price_cny",
        "delivery_mode",
        "delivery_template",
        "webhook_url",
        "webhook_method",
        "webhook_body_template",
        "webhook_response_field",
        "webhook_timeout_sec",
        "supplier_id",
        "upstream_sku",
        "margin_guard",
        "min_profit_cny",
        "max_cost_cny",
        "low_stock_alert",
        "auto_relist",
        "active",
    )
    for f in fields:
        val = getattr(args, f, None)
        if val is not None:
            body[f] = val
    if getattr(args, "supplier_params", None) is not None:
        body["supplier_params"] = _parse_json_object(args.supplier_params, "--supplier-params")
    if getattr(args, "keywords", None) is not None:
        body["title_keywords"] = _split_csv(args.keywords)
    elif for_create and "title_keywords" not in body:
        body["title_keywords"] = []
    if getattr(args, "webhook_headers", None) is not None:
        body["webhook_headers"] = _parse_json_object(args.webhook_headers, "--webhook-headers")
    return body


def _handle_setup_mcp(
    args: argparse.Namespace,
    cfg: ClientConfig,
    stdout: IO[str],
    stderr: IO[str],
) -> int:
    token = cfg.token
    if not token:
        if args.apply_antigravity:
            raise CLIError(
                "Refusing to write empty token to mcp_config.json. Pass --token <API_TOKEN> or set XIANYU_API_TOKEN / API_TOKEN in .env.",
                exit_code=2,
            )
        token = "<YOUR_API_TOKEN>"
        print(
            "Warning: API token not set; using placeholder <YOUR_API_TOKEN>. Pass --token or set XIANYU_API_TOKEN.",
            file=stderr,
        )

    entry = build_mcp_config_entry(cfg.base_url, token)
    if not args.apply_antigravity:
        snippet = merge_mcp_config(None, args.server_name, entry)
        print(json.dumps(snippet, ensure_ascii=False, indent=2), file=stdout)
        return 0

    target = Path(args.config_path).expanduser()
    existing: dict[str, Any] = {}
    if target.exists():
        raw_text = target.read_text(encoding="utf-8").strip()
        if raw_text:
            existing = _parse_json_object(raw_text, str(target))

    merged = merge_mcp_config(existing, args.server_name, entry)
    target.parent.mkdir(parents=True, exist_ok=True)
    tmp_path = target.with_suffix(target.suffix + ".tmp")
    tmp_path.write_text(json.dumps(merged, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    try:
        os.chmod(tmp_path, 0o600)
    except OSError:
        pass
    tmp_path.replace(target)

    if cfg.json_output:
        print(
            json.dumps(
                {
                    "ok": True,
                    "config_path": str(target),
                    "server_name": args.server_name,
                    "serverUrl": entry["serverUrl"],
                },
                ensure_ascii=False,
                indent=2,
            ),
            file=stdout,
        )
    else:
        print(
            f"Updated {target}: merged MCP server '{args.server_name}' -> {entry['serverUrl']}",
            file=stdout,
        )
    return 0


def _handle_setup_skill(
    cfg: ClientConfig,
    stdout: IO[str],
) -> int:
    repo_root = Path(__file__).resolve().parent.parent
    skill_path = repo_root / ".agents" / "skills" / "xianyu-ops" / "SKILL.md"
    cli_path = repo_root / "scripts" / "xyctl.py"
    guide = f"""=== Xianyu Ops — Subscription Local Agent Setup (Zero LLM API Key) ===
推荐用本地订阅制 Agent（Gemini CLI / Claude Code / Antigravity / Codex）直接驱动 `xyctl.py` + 精简 `SKILL.md`：
无需配置额外 LLM API Key，单次加载极低 Token 消耗，且原生支持二进制图片/视频上传与本地卡密文件导入。

1. 配置环境变量（写入 ~/.zshrc 或项目 .env，勿提交到 git）：
   export XIANYU_URL="{cfg.base_url}"
   export XIANYU_API_TOKEN="<YOUR_API_TOKEN>"

2. 一键连通性验证（纯 Python3 标准库，无需激活 venv）：
   python3 {cli_path} status
   python3 {cli_path} cards list

3. 在各 Agent 中挂载 Skill（仓库内已自带 `{skill_path}`）：
   - Antigravity / Codex / Claude Code / Gemini CLI：
     直接在本仓库目录启动即可自动发现 `.agents/skills/xianyu-ops/SKILL.md`；
     如需全局复用，可软链接到对应技能目录：
       ln -sfn "{skill_path.parent}" ~/.agents/skills/xianyu-ops
       ln -sfn "{skill_path.parent}" ~/.claude/skills/xianyu-ops
   - 可选（仅 Antigravity 需要原生 MCP 时）：
     python3 {cli_path} setup-mcp --nas --token "$XIANYU_API_TOKEN" --apply-antigravity
"""
    if cfg.json_output:
        print(
            json.dumps(
                {
                    "ok": True,
                    "base_url": cfg.base_url,
                    "cli_path": str(cli_path),
                    "skill_path": str(skill_path),
                    "guide": guide,
                },
                ensure_ascii=False,
                indent=2,
            ),
            file=stdout,
        )
    else:
        print(guide, file=stdout)
    return 0


def _dispatch(client: XianyuClient, args: argparse.Namespace) -> Any:
    key: str = args.cmd_key

    if key == "status":
        return client.request("GET", "/api/health")
    if key == "dashboard":
        return client.request("GET", "/api/dashboard")
    if key == "audit-logs":
        return client.request("GET", "/api/audit-logs", query={"limit": args.limit})

    # settings
    if key == "settings.get":
        return client.request("GET", "/api/settings")
    if key == "settings.set":
        patch: dict[str, Any] = {}
        if args.data:
            patch.update(_parse_json_object(args.data, "--data"))
        mapping = {
            "automation": "automation_enabled",
            "ai_base_url": "ai_base_url",
            "ai_api_key": "ai_api_key",
            "ai_model": "ai_model",
            "amap_key": "amap_key",
            "wecom_bot_id": "notify_wecom_bot_id",
            "wecom_secret": "notify_wecom_secret",
            "webhook_url": "notify_webhook_url",
            "rate_text": "rate_default_text",
            "polish_hour": "polish_hour",
        }
        for attr, api_field in mapping.items():
            val = getattr(args, attr, None)
            if val is not None:
                patch[api_field] = val
        if args.wecom_chat_ids is not None:
            patch["notify_wecom_chat_ids"] = _split_csv(args.wecom_chat_ids)
        if args.notify_events is not None:
            patch["notify_events"] = _split_csv(args.notify_events)
        if args.regenerate_token:
            patch["regenerate_api_token"] = True
        if not patch:
            raise CLIError("No settings flags provided to update.", exit_code=2)
        return client.request("PATCH", "/api/settings", json_body=patch)
    if key == "settings.test-notify":
        return client.request("POST", "/api/settings/test-notify", json_body={"message": args.message})

    # accounts
    if key == "accounts.list":
        return client.request("GET", "/api/accounts")
    if key == "accounts.add":
        return client.request(
            "POST",
            "/api/accounts",
            json_body={"nickname": args.nickname, "cookie": _read_cookie_arg(args)},
        )
    if key == "accounts.update-cookie":
        body: dict[str, Any] = {"cookie": _read_cookie_arg(args)}
        if args.nickname is not None:
            body["nickname"] = args.nickname
        return client.request("PUT", f"/api/accounts/{args.account_id}/cookie", json_body=body)
    if key == "accounts.toggle":
        patch = {}
        if args.enable and args.disable:
            raise CLIError("Cannot pass both --enable and --disable", exit_code=2)
        if args.enable:
            patch["enabled"] = True
        elif args.disable:
            patch["enabled"] = False
        elif args.enabled is not None:
            patch["enabled"] = args.enabled
        for field in ("nickname", "auto_reply", "auto_delivery", "auto_polish", "auto_rate", "auto_relist"):
            val = getattr(args, field, None)
            if val is not None:
                patch[field] = val
        if not patch:
            raise CLIError("Pass at least one toggle flag (e.g. --enable, --auto-delivery on).", exit_code=2)
        return client.request("PATCH", f"/api/accounts/{args.account_id}", json_body=patch)
    if key == "accounts.verify":
        return client.request("POST", f"/api/accounts/{args.account_id}/verify", json_body={})
    if key == "accounts.delete":
        return client.request("DELETE", f"/api/accounts/{args.account_id}")
    if key == "accounts.qr-start":
        return client.request("POST", "/api/accounts/qr/start", json_body={})
    if key == "accounts.qr-poll":
        return client.request("GET", f"/api/accounts/qr/{urllib.parse.quote(args.session_id)}/poll")
    if key == "accounts.sync":
        return client.request(
            "POST",
            f"/api/accounts/{args.account_id}/sync",
            json_body={"scope": args.scope, "mode": args.mode, "force": bool(args.force)},
        )
    if key == "accounts.sync-status":
        if args.account_id is not None:
            return client.request("GET", f"/api/accounts/{args.account_id}/sync/status")
        return client.request("GET", "/api/sync/status")

    # items
    if key == "items.list":
        return client.request(
            "GET",
            "/api/items",
            query={
                "account_id": args.account_id,
                "status": args.status,
                "keyword": args.keyword,
                "unbound_only": 1 if getattr(args, "unbound_only", False) else None,
                "page": getattr(args, "page", None),
                "page_size": getattr(args, "page_size", None),
            },
        )
    if key == "items.sync":
        acct_id = args.account_id_pos if args.account_id_pos is not None else args.account_id_opt
        if acct_id is None:
            raise CLIError("items sync requires an account ID (positional or --account-id)", exit_code=2)
        return client.request(
            "POST",
            f"/api/accounts/{acct_id}/items/sync",
            json_body={"status": args.status},
        )
    if key in {"items.shelve", "items.unshelve", "items.polish"}:
        act = key.split(".", 1)[1]
        body = {"account_id": args.account_id} if args.account_id is not None else {}
        return client.request("POST", f"/api/items/{urllib.parse.quote(args.item_id)}/{act}", json_body=body)
    if key == "items.delete":
        return client.request(
            "DELETE",
            f"/api/items/{urllib.parse.quote(args.item_id)}",
            query={"account_id": args.account_id},
        )
    if key == "items.edit":
        body = {"dry_run": bool(args.dry_run)}
        for field in ("account_id", "price_cny", "quantity", "title", "description"):
            val = getattr(args, field, None)
            if val is not None:
                body[field] = val
        if getattr(args, "images", None):
            imgs = [p.strip() for p in str(args.images).split(",") if p.strip()]
            if imgs:
                body["image_paths"] = imgs
        if len(body) == 1:
            raise CLIError("items edit requires at least one field (--price, --quantity, --title, --description, --images).", exit_code=2)
        return client.request("PATCH", f"/api/items/{urllib.parse.quote(args.item_id)}", json_body=body)
    if key == "items.bind":
        body = {"product_id": None if args.unbind else args.product_id}
        if args.account_id is not None:
            body["account_id"] = args.account_id
        return client.request("POST", f"/api/items/{urllib.parse.quote(args.item_id)}/bind", json_body=body)

    # publish
    if key == "publish.upload-media":
        return client.upload_media(Path(args.file))
    if key == "publish.categories":
        return client.request("GET", "/api/xianyu/categories")
    if key == "publish.addresses":
        return client.request(
            "GET",
            "/api/xianyu/addresses",
            query={"keywords": args.keyword, "account_id": args.account_id},
        )
    if key == "publish.ai-copy":
        body = {"keyword": args.keyword}
        if args.notes is not None:
            body["notes"] = args.notes
        if args.price_cny is not None:
            body["price_cny"] = args.price_cny
        return client.request("POST", "/api/ai/generate", json_body=body)
    if key == "publish.market-search":
        return client.request(
            "POST",
            "/api/market/search",
            query={"account_id": args.account_id},
            json_body={"keyword": args.keyword},
        )
    if key == "publish.draft-list":
        return client.request("GET", "/api/listings")
    if key == "publish.draft-create":
        images = list(args.image or []) + _split_csv(args.images)
        body = {
            "account_id": args.account_id,
            "product_id": args.product_id,
            "title": args.title,
            "description": args.description,
            "price_cny": args.price_cny,
            "quantity": args.quantity,
            "category_id": args.category_id,
            "address": _parse_address_arg(args.address),
            "image_paths": images,
            "video_path": args.video,
        }
        if args.preset:
            body["is_preset"] = True
        return client.request("POST", "/api/listings", json_body=body)
    if key == "publish.draft-update":
        body = {}
        for field in ("product_id", "title", "description", "price_cny", "quantity", "category_id"):
            val = getattr(args, field, None)
            if val is not None:
                body[field] = val
        if args.address is not None:
            body["address"] = _parse_address_arg(args.address)
        if args.image is not None or args.images is not None:
            body["image_paths"] = list(args.image or []) + _split_csv(args.images)
        if args.video is not None:
            body["video_path"] = args.video
        if args.preset is not None:
            body["is_preset"] = args.preset == "on"
        return client.request("PATCH", f"/api/listings/{args.listing_id}", json_body=body)
    if key == "publish.draft-delete":
        return client.request("DELETE", f"/api/listings/{args.listing_id}")
    if key == "publish.approve":
        return client.request("POST", f"/api/listings/{args.listing_id}/approve", json_body={})
    if key == "publish.run":
        body: dict[str, Any] = {"dry_run": bool(args.dry_run)}
        if args.account_id is not None:
            body["account_id"] = args.account_id
        if args.allow_duplicate:
            body["allow_duplicate"] = True
        return client.request(
            "POST",
            f"/api/listings/{args.listing_id}/publish",
            json_body=body,
        )

    # cards (reusable product cards / 商品卡片)
    if key == "cards.list":
        rows = client.request("GET", "/api/listings")
        if isinstance(rows, list):
            return [
                d
                for d in rows
                if isinstance(d, dict)
                and (
                    d.get("is_preset")
                    or d.get("status") == "preset"
                    or (not d.get("source_listing_id") and d.get("status") not in ("published", "publishing"))
                )
            ]
        return rows
    if key == "cards.create":
        images = list(args.image or []) + _split_csv(args.images)
        body = {
            "account_id": args.account_id,
            "product_id": args.product_id,
            "title": args.title,
            "description": args.description,
            "price_cny": args.price_cny,
            "quantity": args.quantity,
            "category_id": args.category_id,
            "address": _parse_address_arg(args.address),
            "image_paths": images,
            "video_path": args.video,
            "is_preset": True,
        }
        return client.request("POST", "/api/listings", json_body=body)
    if key == "cards.update":
        body = {"is_preset": True}
        for field in ("product_id", "title", "description", "price_cny", "quantity", "category_id"):
            val = getattr(args, field, None)
            if val is not None:
                body[field] = val
        if args.address is not None:
            body["address"] = _parse_address_arg(args.address)
        if args.image is not None or args.images is not None:
            body["image_paths"] = list(args.image or []) + _split_csv(args.images)
        if args.video is not None:
            body["video_path"] = args.video
        return client.request("PATCH", f"/api/listings/{args.card_id}", json_body=body)
    if key == "cards.delete":
        return client.request("DELETE", f"/api/listings/{args.card_id}")
    if key == "cards.publish":
        body = {"dry_run": bool(args.dry_run)}
        if args.account_id is not None:
            body["account_id"] = args.account_id
        if args.allow_duplicate:
            body["allow_duplicate"] = True
        return client.request(
            "POST",
            f"/api/listings/{args.card_id}/publish",
            json_body=body,
        )

    # products & stock
    if key == "products.list":
        return client.request("GET", "/api/products")
    if key == "products.create":
        return client.request("POST", "/api/products", json_body=_build_product_payload(args, for_create=True))
    if key == "products.update":
        payload = _build_product_payload(args, for_create=False)
        if not payload:
            raise CLIError("products update requires at least one field.", exit_code=2)
        return client.request("PATCH", f"/api/products/{args.product_id}", json_body=payload)
    if key == "products.delete":
        return client.request("DELETE", f"/api/products/{args.product_id}")
    if key == "products.test-webhook":
        return client.request("POST", f"/api/products/{args.product_id}/test-webhook", json_body={})
    if key == "products.test-delivery":
        body: dict[str, Any] = {}
        if args.amount is not None:
            body["amount_cny"] = args.amount
        return client.request("POST", f"/api/products/{args.product_id}/test-delivery", json_body=body)

    if key == "suppliers.list":
        return client.request("GET", "/api/suppliers")
    if key == "suppliers.adapters":
        return client.request("GET", "/api/supplier-adapters")
    if key == "suppliers.get":
        return client.request("GET", f"/api/suppliers/{args.supplier_id}")
    if key in {"suppliers.create", "suppliers.update"}:
        sbody: dict[str, Any] = {}
        for fld in ("name", "adapter", "base_url", "enabled"):
            val = getattr(args, fld, None)
            if val is not None:
                sbody[fld] = val
        secret = _read_secret_arg(args)
        if secret:
            sbody["api_key"] = secret
        if getattr(args, "config_file", None):
            cpath = Path(args.config_file).expanduser()
            if not cpath.is_file():
                raise CLIError(f"Config file not found: {cpath}", exit_code=2)
            sbody["config"] = _parse_json_object(cpath.read_text(encoding="utf-8"), "--config-file")
        elif getattr(args, "config", None) is not None:
            sbody["config"] = _parse_json_object(args.config, "--config")
        if key == "suppliers.create":
            return client.request("POST", "/api/suppliers", json_body=sbody)
        if getattr(args, "clear_api_key", False):
            sbody["clear_api_key"] = True
        if not sbody:
            raise CLIError("suppliers update requires at least one field.", exit_code=2)
        return client.request("PATCH", f"/api/suppliers/{args.supplier_id}", json_body=sbody)
    if key == "suppliers.delete":
        return client.request(
            "DELETE", f"/api/suppliers/{args.supplier_id}", query={"force": "true" if args.force else "false"}
        )
    if key == "suppliers.test":
        return client.request("POST", f"/api/suppliers/{args.supplier_id}/test", json_body={})
    if key == "suppliers.catalog":
        return client.request(
            "GET",
            f"/api/suppliers/{args.supplier_id}/catalog",
            query={"q": args.q or None, "limit": args.limit, "refresh": "true" if args.refresh else None},
        )

    if key == "stock.list":
        return client.request(
            "GET",
            "/api/inventory",
            query={"product_id": args.product_id, "consumed": args.consumed},
        )
    if key == "stock.add":
        collected: list[str] = []
        if args.file:
            fpath = Path(args.file).expanduser()
            if not fpath.is_file():
                raise CLIError(f"Stock file not found: {fpath}", exit_code=2)
            collected.extend(fpath.read_text(encoding="utf-8").splitlines())
        if args.lines:
            for item in args.lines:
                collected.extend(str(item).splitlines())
        if args.stdin:
            collected.extend(sys.stdin.read().splitlines())
        cleaned = [ln.strip() for ln in collected if ln.strip()]
        if not cleaned:
            raise CLIError("No non-empty stock lines provided (use --file, --lines, or --stdin).", exit_code=2)
        return client.request(
            "POST",
            "/api/inventory",
            json_body={"product_id": args.product_id, "lines": cleaned},
        )
    if key == "stock.delete":
        return client.request("DELETE", f"/api/inventory/{args.inventory_id}")

    # orders
    if key == "orders.list":
        return client.request(
            "GET",
            "/api/orders",
            query={
                "account_id": args.account_id,
                "status": args.status,
                "q": getattr(args, "q", None),
                "date_from": getattr(args, "date_from", None),
                "date_to": getattr(args, "date_to", None),
                "sort": getattr(args, "sort", None),
                "order": getattr(args, "order", None),
                "page": getattr(args, "page", None),
                "page_size": getattr(args, "page_size", None),
                "limit": None if getattr(args, "page", None) is not None else args.limit,
            },
        )
    if key == "orders.detail":
        return client.request("GET", f"/api/orders/{args.order_id}")
    if key == "orders.summary":
        return client.request(
            "GET",
            "/api/orders/summary",
            query={
                "account_id": args.account_id,
                "q": args.q,
                "date_from": args.date_from,
                "date_to": args.date_to,
            },
        )
    if key == "orders.sync":
        body: dict[str, Any] = {}
        if args.account_id is not None:
            body["account_id"] = args.account_id
        if getattr(args, "mode", None):
            body["mode"] = args.mode
        return client.request("POST", "/api/orders/sync", json_body=body)
    if key == "orders.history-sync":
        body = {"mode": args.mode, "force": bool(args.force)}
        if args.account_id is not None:
            body["account_id"] = args.account_id
        return client.request("POST", "/api/orders/history-sync", json_body=body)
    if key == "orders.sync-status":
        return client.request(
            "GET",
            "/api/orders/history-sync/status",
            query={"account_id": args.account_id},
        )
    if key == "orders.fulfill":
        return client.request(
            "POST",
            f"/api/orders/{args.order_id}/fulfill",
            json_body={"dry_run": bool(args.dry_run), "force_retry": bool(args.force_retry)},
        )
    if key == "orders.ship":
        return client.request(
            "POST",
            f"/api/orders/{args.order_id}/ship",
            json_body={"dry_run": bool(args.dry_run)},
        )

    # messages & rules
    if key == "messages.list":
        return client.request(
            "GET",
            "/api/messages",
            query={
                "account_id": args.account_id,
                "conversation_id": args.conversation_id,
                "limit": args.limit,
            },
        )
    if key == "messages.send":
        return client.request(
            "POST",
            "/api/messages/send",
            json_body={
                "account_id": args.account_id,
                "conversation_id": args.conversation_id,
                "receiver_id": args.receiver_id,
                "content": args.content,
                "dry_run": bool(args.dry_run),
            },
        )
    if key == "chat.conversations":
        return client.request(
            "GET",
            "/api/chat/conversations",
            query={
                "account_id": args.account_id,
                "role": args.role,
                "q": args.q or None,
                "unread_only": 1 if args.unread_only else None,
                "limit": args.limit,
                "offset": args.offset,
            },
        )
    if key == "chat.thread":
        return client.request(
            "GET",
            f"/api/chat/conversations/{args.conv_id}/messages",
            query={"before": args.before, "limit": args.limit},
        )
    if key == "chat.sync":
        return client.request(
            "POST",
            "/api/chat/sync",
            json_body={"account_id": args.account_id, "mode": args.mode},
        )
    if key == "chat.sync_status":
        return client.request("GET", "/api/chat/sync/status", query={"account_id": args.account_id})
    if key == "chat.reply":
        return client.request(
            "POST",
            f"/api/chat/conversations/{args.conv_id}/reply",
            json_body={"content": args.content, "dry_run": bool(args.dry_run)},
        )
    if key == "chat.read":
        if args.all or not args.conv_id:
            return client.request("POST", "/api/chat/read-all", query={"account_id": args.account_id})
        return client.request("POST", f"/api/chat/conversations/{args.conv_id}/read", json_body={})
    if key == "rules.list":
        return client.request("GET", "/api/rules")
    if key == "rules.create":
        return client.request(
            "POST",
            "/api/rules",
            json_body={
                "name": args.name,
                "keyword": args.keyword,
                "match_type": args.match_type,
                "reply_text": args.reply_text,
                "account_id": args.account_id,
                "item_id": args.item_id,
                "enabled": args.enabled,
            },
        )
    if key == "rules.update":
        body = {}
        for field in ("name", "keyword", "match_type", "reply_text", "item_id", "enabled"):
            val = getattr(args, field, None)
            if val is not None:
                body[field] = val
        if args.global_scope:
            body["account_id"] = None
        elif args.account_id is not None:
            body["account_id"] = args.account_id
        if not body:
            raise CLIError("rules update requires at least one field.", exit_code=2)
        return client.request("PATCH", f"/api/rules/{args.rule_id}", json_body=body)
    if key == "rules.delete":
        return client.request("DELETE", f"/api/rules/{args.rule_id}")

    # direct MCP JSON-RPC helper
    if key == "mcp.tools":
        return client.request(
            "POST",
            "/mcp",
            json_body={"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}},
        )
    if key == "mcp.call":
        tool_args = _parse_json_object(args.args, "--args")
        return client.request(
            "POST",
            "/mcp",
            json_body={
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": args.tool_name, "arguments": tool_args},
            },
        )

    raise CLIError(f"Unhandled command: {key}", exit_code=2)


def main(
    argv: Sequence[str] | None = None,
    *,
    stdout: IO[str] | None = None,
    stderr: IO[str] | None = None,
    environ: Mapping[str, str] | None = None,
    cwd: Path | None = None,
) -> int:
    out = stdout or sys.stdout
    err = stderr or sys.stderr
    parser = build_parser()
    try:
        args = parser.parse_args(list(argv) if argv is not None else None)
    except SystemExit as exc:
        return int(exc.code) if isinstance(exc.code, int) else 2

    try:
        cfg = resolve_config(args, environ=environ, cwd=cwd)
        if args.cmd_key == "setup-mcp":
            return _handle_setup_mcp(args, cfg, out, err)
        if args.cmd_key == "setup-skill":
            return _handle_setup_skill(cfg, out)

        client = XianyuClient(cfg)
        result = _dispatch(client, args)
        if cfg.json_output:
            print(json.dumps(result, ensure_ascii=False, indent=2), file=out)
        else:
            print(_format_compact(args.cmd_key, result), file=out)
        return 0
    except CLIError as exc:
        if bool(getattr(args, "json", False)) and exc.payload is not None:
            print(json.dumps(exc.payload, ensure_ascii=False, indent=2), file=err)
        else:
            print(f"Error: {exc.message}", file=err)
        return exc.exit_code


if __name__ == "__main__":
    raise SystemExit(main())
