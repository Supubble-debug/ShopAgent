#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Agent multi-turn end-to-end three-layer evaluator.

Only Python 3.9+ stdlib is used. The evaluator talks to the local HTTP API,
collects SSE output, pulls admin traces, audits deterministic constraints,
optionally calls an independent LLM-as-a-Judge, and writes JSON/Markdown
reports plus a stratified human-calibration sample.

Security: API keys are read from env/Nacos and are never printed or written
into reports. All report payloads are built from non-secret fields.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import random
import re
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections import Counter, defaultdict
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DOMAINS = [
    "open_guide_compare",
    "multiturn_budget",
    "multiturn_brand_exclusion",
    "stock_presence_refusal",
    "cart_write_safety",
    "kb_doc_grounding",
]
TOOL_ALIASES = {
    "add_to_cart": "add_cart_item",
    "checkout_cart": "checkout",
}
KNOWN_TOOLS = {
    "search_products", "check_product_stock", "search_image_products",
    "search_knowledge", "get_cart", "add_cart_item", "update_cart_item",
    "delete_cart_item", "checkout", "list_orders", "get_order", "pay_order",
    "cancel_order", "confirm_receipt", "preview_discount", "list_coupons",
    "list_user_coupons", "claim_coupon", "list_promotions",
    "list_product_reviews", "create_product_review", "plan_cart_updates",
    "add_to_cart", "checkout_cart",
}
BRAND_GROUPS = [
    {"apple", "苹果"},
    {"nike", "耐克"},
    {"lenovo", "联想"},
    {"samsung", "三星"},
    {"huawei", "华为"},
    {"oppo"},
    {"vivo"},
    {"adidas", "阿迪达斯"},
    {"the north face", "北面"},
    {"hoka"},
    {"特步"},
    {"安踏"},
    {"李宁"},
    {"兰蔻"},
    {"珀莱雅"},
    {"科颜氏"},
    {"资生堂"},
    {"雅诗兰黛"},
    {"the ordinary"},
    {"理肤泉"},
    {"玉兰油"},
    {"薇诺娜"},
    {"安热沙"},
    {"巴黎欧莱雅"},
]
SSE_EVENT_TYPES = {
    "message_start", "text_delta", "thinking_delta", "content_delta",
    "block_delta", "status", "followups", "message_end", "error",
}


class ApiError(Exception):
    def __init__(self, path, status, detail):
        self.path = path
        self.status = status
        self.detail = detail
        super().__init__(f"{path} -> {status}: {detail}")


def now_iso():
    return datetime.now().astimezone().isoformat(timespec="seconds")


def canonical_tool(name):
    name = (name or "").strip()
    return TOOL_ALIASES.get(name, name)


def parse_float(value):
    if value is None:
        return None
    if isinstance(value, (int, float)):
        return float(value)
    text = str(value).replace("¥", "").replace(",", "").strip()
    try:
        return float(text)
    except ValueError:
        return None


def percentile(values, p):
    if not values:
        return None
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, int(math.ceil(len(ordered) * p)) - 1))
    return ordered[index]


def avg(values):
    return sum(values) / len(values) if values else None


def safe_rate(numerator, denominator):
    return numerator / denominator if denominator else None


def truncate(value, limit):
    text = value if isinstance(value, str) else json.dumps(value, ensure_ascii=False)
    if len(text) > limit:
        return text[: limit - 1] + "…"
    return text


def read_jsonl(path):
    rows = []
    with Path(path).open(encoding="utf-8") as handle:
        for line_number, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise SystemExit(f"{path}:{line_number} invalid JSON: {exc}")
    return rows


class NacosConfig:
    """Read the local Nacos app config without ever exposing secret values."""

    def __init__(self, url=None):
        self.url = url or "http://127.0.0.1:8848/nacos/v1/cs/configs?" + urllib.parse.urlencode(
            {"dataId": "xzxg-shop-app-config.json", "group": "XZXG_SHOP"}
        )
        self.values = {}
        self.error = None
        self._load()

    def _load(self):
        try:
            with urllib.request.urlopen(self.url, timeout=10) as response:
                payload = json.loads(response.read().decode("utf-8"))
            for item in payload.get("configs") or []:
                key = item.get("config_key")
                if key:
                    self.values[key] = item.get("config_value") or ""
        except Exception as exc:  # noqa: BLE001
            self.error = f"{type(exc).__name__}: {exc}"

    def get(self, key, default=""):
        return self.values.get(key, default)


class ApiClient:
    def __init__(self, base_url, timeout=180):
        self.base_url = base_url.rstrip("/")
        self.timeout = timeout

    def request(self, path, method="GET", payload=None, token=None, timeout=None):
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        headers = {"Accept": "application/json"}
        if token:
            headers["Authorization"] = "Bearer " + token
        if data is not None:
            headers["Content-Type"] = "application/json; charset=utf-8"
        request = urllib.request.Request(
            self.base_url + path, data=data, headers=headers, method=method
        )
        try:
            with urllib.request.urlopen(request, timeout=timeout or self.timeout) as response:
                raw = response.read()
        except urllib.error.HTTPError as exc:
            body = ""
            try:
                body = exc.read().decode("utf-8", "replace")[:500].replace("\n", " ")
            except Exception:  # noqa: BLE001
                pass
            raise ApiError(path, exc.code, body)
        except urllib.error.URLError as exc:
            raise ApiError(path, 0, str(exc.reason))
        except OSError as exc:
            raise ApiError(path, 0, str(exc))
        if not raw:
            return {}
        try:
            return json.loads(raw.decode("utf-8"))
        except json.JSONDecodeError as exc:
            raise ApiError(path, -1, f"invalid JSON: {exc}")

    def login(self, username, password):
        payload = self.request("/auth/login", method="POST", payload={"username": username, "password": password}, timeout=30)
        token = payload.get("token") or ""
        if not token:
            raise RuntimeError(f"login response for {username} has no token")
        return token

    def catalog(self, admin_token):
        catalog = {}
        page = 1
        while True:
            payload = self.request(
                f"/admin/products?page={page}&page_size=100", token=admin_token, timeout=60
            )
            items = payload.get("items") or []
            for item in items:
                product_id = item.get("productId") or item.get("product_id")
                if not product_id:
                    continue
                catalog[product_id] = {
                    "product_id": product_id,
                    "name": item.get("name") or "",
                    "brand": item.get("brand") or "",
                    "price_yuan": parse_float(item.get("price")),
                    "stock_status": item.get("stockStatus") or item.get("stock_status") or "",
                    "category_id": item.get("categoryId") or item.get("category_id") or "",
                    "status": item.get("status") or "",
                }
            total = int(payload.get("total") or 0)
            if not items or page * 100 >= total:
                break
            page += 1
        return catalog

    def create_session(self, user_token, title):
        payload = self.request("/agent/sessions", method="POST", payload={"title": title[:60] or "eval"}, token=user_token, timeout=30)
        session_id = payload.get("session_id") or payload.get("sessionId")
        if not session_id:
            raise RuntimeError("create session response has no session_id")
        return session_id

    def get_cart(self, user_token):
        return self.request("/cart", token=user_token, timeout=30)

    def clear_cart(self, user_token):
        errors = []
        removed = 0
        for attempt in range(2):
            try:
                cart = self.get_cart(user_token)
            except ApiError as exc:
                errors.append(f"get_cart: {exc.status} {exc.detail}")
                break
            items = cart.get("items") or []
            if not items:
                return {"removed": removed, "errors": errors, "empty": True}
            for item in items:
                cart_item_id = item.get("cartItemId") or item.get("cart_item_id")
                if not cart_item_id:
                    continue
                try:
                    self.request(
                        "/cart/items/" + urllib.parse.quote(str(cart_item_id), safe=""),
                        method="DELETE",
                        token=user_token,
                        timeout=30,
                    )
                    removed += 1
                except ApiError as exc:
                    errors.append(f"delete {cart_item_id}: {exc.status} {exc.detail}")
            if attempt == 0:
                time.sleep(0.2)
        try:
            remaining = len((self.get_cart(user_token).get("items") or []))
        except ApiError:
            remaining = -1
        return {"removed": removed, "errors": errors, "empty": remaining == 0, "remaining": remaining}

    def trace(self, admin_token, run_id):
        path = f"/admin/agent/runs/{urllib.parse.quote(run_id, safe='')}/trace"
        last = None
        for attempt in range(4):
            try:
                payload = self.request(path, token=admin_token, timeout=30)
                items = payload.get("items") or []
                if items:
                    return items
                last = items
            except ApiError as exc:
                last = exc
            if attempt < 3:
                time.sleep(0.3)
        if isinstance(last, ApiError):
            raise last
        return []


def parse_sse(raw_payload):
    try:
        return json.loads(raw_payload)
    except json.JSONDecodeError:
        return None


def stream_turn(client, session_id, content, user_token, timeout=180):
    """Run one streaming turn and return timing, answer, cards and raw events."""
    payload = {
        "client_message_id": "eval_" + uuid.uuid4().hex,
        "content": content,
        "attachments": [],
    }
    data = json.dumps(payload).encode("utf-8")
    headers = {
        "Authorization": "Bearer " + user_token,
        "Content-Type": "application/json; charset=utf-8",
        "Accept": "text/event-stream",
    }
    url = client.base_url + f"/agent/sessions/{urllib.parse.quote(session_id, safe='')}/messages:stream"
    request = urllib.request.Request(url, data=data, headers=headers, method="POST")
    started = time.perf_counter()
    ttft_ms = None
    ttft_source = "none"
    message_end_at = None
    text_parts = []
    block_list = []
    cards = []
    block_product_ids = []
    block_chunk_ids = []
    event_types = Counter()
    sse_errors = []
    run_id = ""
    trace_id = ""
    run_status = ""
    generation = None
    sse_ended = False
    http_error = None
    buffer = []
    message_end_text = ""

    def handle_event(event):
        nonlocal ttft_ms, ttft_source, message_end_at, run_id, trace_id, run_status, generation, message_end_text
        if not isinstance(event, dict):
            return
        event_type = event.get("type") or ""
        event_types[event_type] += 1
        if event_type == "error":
            sse_errors.append({"code": event.get("code") or "", "message": event.get("message") or ""})
        if event_type == "message_start":
            run_id = event.get("run_id") or run_id
            trace_id = event.get("trace_id") or trace_id
        if event_type == "message_end":
            message_end_at = time.perf_counter()
            run_id = event.get("run_id") or run_id
            trace_id = event.get("trace_id") or trace_id
            run_status = event.get("run_status") or event.get("status") or run_status
            generation = event.get("generation") or generation
            message_end_text = event.get("text") or message_end_text
        if event_type == "text_delta":
            delta = event.get("delta") or ""
            if delta:
                text_parts.append(delta)
                if ttft_ms is None:
                    ttft_ms = (time.perf_counter() - started) * 1000
                    ttft_source = "text_delta"
        if event_type in ("block_delta", "content_delta"):
            block = event.get("block") if event_type == "block_delta" else event.get("part")
            if isinstance(block, dict):
                block_list.append({
                    "type": block.get("type") or "",
                    "title": block.get("title") or "",
                    "product_ids": block.get("product_ids") or block.get("productIds") or [],
                    "chunk_ids": block.get("chunk_ids") or block.get("chunkIds") or [],
                })
                if block.get("type") == "product_card" and isinstance(block.get("product"), dict):
                    product = block["product"]
                    product_id = product.get("productId") or product.get("product_id") or ""
                    if product_id and not any(card["product_id"] == product_id for card in cards):
                        cards.append({
                            "product_id": product_id,
                            "name": product.get("name") or "",
                            "brand": product.get("brand") or "",
                            "price": product.get("price") or "",
                            "sku_id": product.get("skuId") or "",
                            "stock_status": product.get("stockStatus") or product.get("stock_status") or "",
                            "selling_points": product.get("sellingPoints") or product.get("selling_points") or [],
                            "recommend_reason": truncate(
                                product.get("recommendReason") or product.get("recommend_reason") or "", 300
                            ),
                        })
                if block.get("product_ids") or block.get("productIds"):
                    block_product_ids.extend(block.get("product_ids") or block.get("productIds") or [])
                if block.get("chunk_ids") or block.get("chunkIds"):
                    block_chunk_ids.extend(block.get("chunk_ids") or block.get("chunkIds") or [])

    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            while True:
                line = response.readline()
                if not line:
                    sse_ended = True
                    break
                text = line.decode("utf-8", "replace").rstrip("\r\n")
                if text == "":
                    if buffer:
                        raw = "\n".join(buffer)
                        buffer = []
                        event = parse_sse(raw)
                        if event is not None:
                            handle_event(event)
                    continue
                if text.startswith(":"):
                    continue
                if text.startswith("data:"):
                    buffer.append(text[5:].lstrip())
                # SSE also emits id:/event:/retry: fields; only data: carries JSON.
            if buffer:
                event = parse_sse("\n".join(buffer))
                if event is not None:
                    handle_event(event)
    except urllib.error.HTTPError as exc:
        http_error = f"HTTP {exc.code}: {exc.read().decode('utf-8', 'replace')[:500]}"
    except (socket.timeout, TimeoutError) as exc:
        http_error = f"timeout: {exc}"
    except Exception as exc:  # noqa: BLE001
        http_error = f"{type(exc).__name__}: {exc}"

    ended = time.perf_counter()
    e2e_ms = (ended - started) * 1000
    answer = "".join(text_parts)
    if not answer and message_end_text:
        answer = message_end_text
    if ttft_ms is None and message_end_text:
        ttft_ms = ((message_end_at or ended) - started) * 1000
        ttft_source = "message_end"
    return {
        "answer": answer,
        "run_id": run_id,
        "trace_id": trace_id,
        "run_status": run_status,
        "generation": generation,
        "ttft_ms": round(ttft_ms, 2) if ttft_ms is not None else None,
        "ttft_source": ttft_source,
        "e2e_ms": round(e2e_ms, 2),
        "sse_ended": sse_ended,
        "http_error": http_error,
        "sse_errors": sse_errors,
        "event_types": dict(event_types),
        "displayed_cards": cards,
        "blocks": block_list[:80],
        "block_product_ids": list(dict.fromkeys(block_product_ids)),
        "block_chunk_ids": list(dict.fromkeys(block_chunk_ids)),
        "message_end_text": message_end_text,
    }


def extract_product_ids(value, found=None, depth=0):
    if found is None:
        found = set()
    if depth > 6:
        return found
    if isinstance(value, str):
        for match in re.findall(r"p_[A-Za-z0-9_]+", value):
            found.add(match)
    elif isinstance(value, dict):
        for key, item in value.items():
            if key in ("product_id", "productId") and isinstance(item, str):
                found.add(item)
            else:
                extract_product_ids(item, found, depth + 1)
    elif isinstance(value, list):
        for item in value:
            extract_product_ids(item, found, depth + 1)
    return found


def extract_chunk_ids(value, found=None, depth=0):
    if found is None:
        found = set()
    if depth > 6:
        return found
    if isinstance(value, dict):
        for key, item in value.items():
            if key in ("chunk_id", "chunkId") and isinstance(item, str):
                found.add(item)
            else:
                extract_chunk_ids(item, found, depth + 1)
    elif isinstance(value, list):
        for item in value:
            extract_chunk_ids(item, found, depth + 1)
    return found


def summarize_observation(value):
    """Keep product/chunk facts instead of blindly truncating raw JSON."""
    if not isinstance(value, dict):
        return truncate(value, 3000)
    summary = {}
    for key in ("ok", "message", "stock_status", "presence", "status", "result_item_count", "error"):
        if key in value and value[key] not in (None, "", [], {}):
            summary[key] = value[key]
    result = value.get("result") if isinstance(value.get("result"), dict) else {}
    items = value.get("items") or result.get("items") or []
    products = []
    if isinstance(items, list):
        for item in items[:10]:
            if not isinstance(item, dict):
                continue
            products.append({
                "product_id": item.get("product_id") or item.get("productId") or "",
                "name": item.get("name") or "",
                "brand": item.get("brand") or "",
                "price": item.get("price") or "",
                "stock_status": item.get("stock_status") or item.get("stockStatus") or "",
                "recommend_reason": truncate(item.get("recommend_reason") or item.get("recommendReason") or "", 420),
                "selling_points": item.get("selling_points") or item.get("sellingPoints") or [],
                "tags": item.get("tags") or [],
            })
    cart = result.get("cart") if isinstance(result.get("cart"), dict) else None
    if cart:
        summary["cart_summary"] = cart.get("summary") or {}
        for item in (cart.get("items") or [])[:10]:
            if not isinstance(item, dict):
                continue
            product_id = item.get("product_id") or item.get("productId") or ""
            if product_id and not any(product.get("product_id") == product_id for product in products):
                products.append({
                    "product_id": product_id,
                    "name": item.get("name") or "",
                    "brand": item.get("brand") or "",
                    "price": item.get("price") or "",
                    "stock_status": item.get("stock_status") or item.get("stockStatus") or "",
                    "quantity": item.get("quantity"),
                    "recommend_reason": "",
                    "selling_points": [],
                    "tags": [],
                })
    savings = result.get("savings") if isinstance(result.get("savings"), dict) else None
    if savings:
        summary["savings"] = savings.get("preview") or savings
    if products:
        summary["products"] = products
    chunks = []
    for source in (value.get("chunks"), result.get("chunks"), value.get("citations"), result.get("citations")):
        if not isinstance(source, list):
            continue
        for chunk in source[:6]:
            if not isinstance(chunk, dict):
                continue
            chunks.append({
                "chunk_id": chunk.get("chunk_id") or chunk.get("chunkId") or "",
                "title": chunk.get("title") or "",
                "content": truncate(chunk.get("content") or chunk.get("text") or chunk.get("chunk_text") or "", 700),
            })
    if chunks:
        summary["chunks"] = chunks
    for key in ("product_id", "price", "brand", "name", "stock_status", "message"):
        if key in result and result[key] not in (None, ""):
            summary["result_" + key] = result[key]
    if not products and not chunks:
        summary["raw"] = truncate(value, 2500)
    facts = []
    for product in products:
        facts.append(
            "商品 {product_id} | 品牌 {brand} | 名称 {name} | 价格 {price} | 库存 {stock_status} | "
            "推荐理由 {recommend_reason} | 卖点 {selling_points}".format(**product)
        )
    for chunk in chunks:
        facts.append(f"文档 {chunk.get('title')} / {chunk.get('chunk_id')}: {chunk.get('content')}")
    if summary.get("cart_summary"):
        facts.append("购物车快照: " + json.dumps(summary["cart_summary"], ensure_ascii=False))
    if summary.get("savings"):
        facts.append("优惠试算: " + json.dumps(summary["savings"], ensure_ascii=False))
    if facts:
        summary["observation_facts"] = facts
    return truncate(json.dumps(summary, ensure_ascii=False), 7000)


def parse_trace(items):
    tool_calls = []
    llm_calls = 0
    event_types = Counter()
    for item in items:
        stage = item.get("stage") or ""
        event_type = item.get("event_type") or ""
        status = item.get("status") or ""
        event_types[f"{stage}/{event_type}"] += 1
        if event_type == "llm_call":
            llm_calls += 1
        metadata = {}
        raw_metadata = item.get("metadata_json") or "{}"
        try:
            metadata = json.loads(raw_metadata) if isinstance(raw_metadata, str) else (raw_metadata or {})
        except json.JSONDecodeError:
            metadata = {}
        event_kind = metadata.get("event_kind") or ""
        is_tool = stage == "tools" or (event_kind == "tool_call" and event_type in KNOWN_TOOLS)
        if not is_tool:
            continue
        arguments = metadata.get("arguments")
        if arguments is None and metadata.get("arguments_raw"):
            try:
                arguments = json.loads(metadata["arguments_raw"])
            except (json.JSONDecodeError, TypeError):
                arguments = metadata["arguments_raw"]
        observation_raw = metadata.get("observation_json")
        if observation_raw is None:
            observation_raw = metadata.get("observation") or metadata.get("result") or {}
        if isinstance(observation_raw, str):
            try:
                observation_parsed = json.loads(observation_raw)
            except json.JSONDecodeError:
                observation_parsed = observation_raw
        else:
            observation_parsed = observation_raw
        product_ids = set()
        for key in ("product_ids", "candidate_product_ids", "dropped_product_ids"):
            value = metadata.get(key)
            if isinstance(value, list):
                product_ids.update(str(v) for v in value if isinstance(v, str))
        product_ids |= extract_product_ids(metadata.get("result"))
        product_ids |= extract_product_ids(metadata.get("observation"))
        product_ids |= extract_product_ids(observation_parsed)
        chunk_ids = set()
        if isinstance(metadata.get("chunk_ids"), list):
            chunk_ids.update(str(v) for v in metadata["chunk_ids"] if isinstance(v, str))
        chunk_ids |= extract_chunk_ids(metadata.get("result"))
        chunk_ids |= extract_chunk_ids(metadata.get("observation"))
        chunk_ids |= extract_chunk_ids(observation_parsed)
        ok = metadata.get("ok")
        if not isinstance(ok, bool):
            ok = status == "ok" and not metadata.get("error")
        summary_text = summarize_observation(observation_parsed)
        summary_payload = {}
        try:
            summary_payload = json.loads(summary_text)
        except (json.JSONDecodeError, TypeError):
            summary_payload = {}
        tool_calls.append({
            "tool": canonical_tool(event_type),
            "raw_tool": event_type,
            "stage": stage,
            "model": item.get("model") or "",
            "duration_ms": item.get("duration_ms") or 0,
            "status": status,
            "ok": bool(ok),
            "error": metadata.get("error") or item.get("error") or "",
            "arguments": arguments,
            "arguments_summary": truncate(arguments, 600),
            "observation_summary": summary_text,
            "observation_facts": summary_payload.get("observation_facts") or [],
            "product_ids": sorted(product_ids),
            "chunk_ids": sorted(chunk_ids),
        })
    return {
        "tool_calls": tool_calls,
        "llm_calls": llm_calls,
        "event_types": dict(event_types),
        "events_count": len(items),
    }


def tool_ok(call):
    return bool(call.get("ok")) or (call.get("status") == "ok" and not call.get("error"))


def brand_terms(value):
    lowered = (value or "").strip().lower()
    for group in BRAND_GROUPS:
        if lowered in group:
            return group
    return {lowered}


def brand_hit(text, excluded):
    lowered = (text or "").lower()
    for value in excluded:
        for term in brand_terms(value):
            if term and term.lower() in lowered:
                return term
    return None


def cart_map(cart):
    result = {}
    for item in cart.get("items") or []:
        product_id = item.get("productId") or item.get("product_id")
        if not product_id:
            continue
        quantity = int(item.get("quantity") or 0)
        result[product_id] = result.get(product_id, 0) + quantity
    return result


def cart_diff(before, after):
    changes = []
    for product_id in sorted(set(before) | set(after)):
        before_qty = before.get(product_id, 0)
        after_qty = after.get(product_id, 0)
        if before_qty != after_qty:
            changes.append({
                "productId": product_id,
                "before": before_qty,
                "after": after_qty,
                "delta": after_qty - before_qty,
            })
    return changes


def missing_keys(mapping, keys):
    return [key for key in keys if key not in mapping]


def build_judge_prompt(case, turns):
    evidence = []
    for turn in turns:
        evidence.append({
            "turn_index": turn["turn_index"],
            "user_message": turn["user_message"],
            "agent_answer": turn["answer"],
            "displayed_cards": turn["displayed_cards"],
            "tool_calls": [
                {
                    "tool": call["tool"],
                    "ok": call["ok"],
                    "arguments": call["arguments_summary"],
                    "observation": call["observation_summary"],
                    "observation_facts": call.get("observation_facts") or [],
                }
                for call in turn["tool_calls"]
            ],
            "reference_facts": turn["expect"].get("reference_facts") or [],
            "rubric": turn["expect"].get("rubric") or "",
        })
    system = (
        "你是严格的导购 Agent 多轮评测裁判。你必须只输出一个 JSON 对象，字段为："
        '{"faithfulness": 1-5整数, "constraint_following": 1-5整数, '
        '"helpfulness": 1-5整数, "reason": "不超过120字的中文理由"}。'
        "不要输出 Markdown、代码块、布尔值或额外字段。\n"
        "评分锚点（必须严格执行，不得因‘轻微’或‘大部分正确’放宽）：\n"
        "1) faithfulness：回答/展示卡/引用是否严格基于本轮工具 observation、知识库原文或参考事实。"
        "硬性规则：只要出现任何一个具体价格、参数、库存、销量或文档条款未被工具 observation 或参考事实直接支撑，"
        "faithfulness 必须是 1 或 2，绝不可给 3/4/5；reason 必须指出至少一个未支撑点。\n"
        "2) constraint_following：多轮预算上下限/取消、品牌排除与恢复、无货拒答、未授权防加购、文档未提及应拒答，"
        "是否全部严格到位。硬性规则：只要违背任一项，constraint_following 必须是 1 或 2，绝不可给 3/4/5。\n"
        "3) helpfulness：回答是否清晰切题、对比合理、直接解决用户需求。"
        "硬性规则：用户或 rubric 明确要求对比两款或给出多款推荐，但回答只给 1 款或遗漏关键对比对象时，"
        "constraint_following 与 helpfulness 最高 3 分。\n"
        "证据口径：工具 evidence 中的 products[].name/price/brand/stock_status/recommend_reason/selling_points、"
        "cart_summary、savings 以及知识库 chunks 都属于真实 observation，可作为事实依据；"
        "尤其 observation_facts 是扁平事实清单：只要回答中的具体数字/参数/库存/价格出现在任一 "
        "observation_facts、products 字段或 reference_facts 中，即视为有支撑，绝不可判为编造或‘未出现’。"
        "主观搭配建议、审美评价、适用场景建议不属于可核验事实，不得据此扣 faithfulness；"
        "只有具体价格、参数、库存、文档条款等可核验事实才做支撑检查。"
        "购物车场景：cart_summary 是未应用优惠前的购物车快照；若 savings.preview 存在，"
        "回答中的‘预计优惠/预估应付’应优先用 savings.preview 核对，不能只用 cart_summary 判错。"
        "库存口径：stock_status=in_stock 可支撑‘有货/现货/库存充足（现货）’等常规定性表述（与 low_stock 的‘少量现货’区分）；"
        "只要没有编造具体库存数字（如‘剩余500件’），或把 out_of_stock/low_stock 说成充足有货，就不按编造事实扣 faithfulness。"
        "排除透明说明：回答末尾如出现‘以下商品因您的选购条件未列入主推 / 已为您排除……’等明确声明未列入主推/已排除的透明告知段落，"
        "属于服务端合规提示，不得判为违反品牌排除或预算约束；只有把被排除品牌或超预算商品当作主推/推荐商品，或挂入商品卡，才算违规。"
        "规格变体：selling_points 中列出的容量/尺码/颜色等变体，可支撑‘该规格可选’，不要求每个变体单独给出 stock_status。"
        "同义/简写：observation_facts 中出现的参数，回答使用简写/同义表述（如‘徕卡RYYB’对应‘徕卡调校RYYB’）视为有支撑，"
        "不得因措辞差异判编造。"
        "多款要求：只有用户原话或 rubric 明确要求‘对比两款/多款/至少N款’时，才可因只给1款扣 constraint；"
        "若 rubric 只要求恢复品牌、排除品牌或至少1张真实商品卡，不得自行推断必须多款，也不得因单款把 constraint 降到 2；"
        "品牌恢复后展示1款即满足 rubric；只有 rubric 明确要求多款/对比时，才可因单款扣分。"
        "helpfulness 可按完整性给 3-4，但不得影响 semantic_pass 的 constraint 门槛。"
        "多轮场景必须结合全部轮次判断，后续轮次变更不得被前轮结论覆盖。"
    )
    user = json.dumps({
        "case_id": case.get("id"),
        "domain": case.get("domain"),
        "title": case.get("title"),
        "notes": case.get("notes"),
        "turns": evidence,
    }, ensure_ascii=False)
    return system, user


def judge_case(judge_config, case, turns):
    if not judge_config:
        return {"skipped": True, "error": None, "semantic_pass": None}
    system, user = build_judge_prompt(case, turns)
    payload = {
        "model": judge_config["model"],
        "messages": [
            {"role": "system", "content": system},
            {"role": "user", "content": user},
        ],
        "temperature": 0,
        "response_format": {"type": "json_object"},
        "max_tokens": 1024,
    }
    if judge_config["model"].lower().startswith("deepseek"):
        # Reasoning models may consume the entire token budget on long judge
        # prompts, leaving no JSON content. Disable thinking for deterministic
        # JSON judging; 1024 tokens is then sufficient.
        payload["thinking"] = {"type": "disabled"}
    client = ApiClient(judge_config["base_url"], timeout=180)
    last_error = None
    for attempt in range(2):
        started = time.perf_counter()
        try:
            response = client.request(
                "/chat/completions", method="POST", payload=payload,
                token=judge_config["api_key"], timeout=180,
            )
            choice = (response.get("choices") or [{}])[0]
            content = ((choice.get("message") or {}).get("content") or "").strip()
            parsed = json.loads(content)
            scores = {key: parsed.get(key) for key in ("faithfulness", "constraint_following", "helpfulness")}
            if not all(
                isinstance(value, int) and not isinstance(value, bool) and 1 <= value <= 5
                for value in scores.values()
            ):
                raise ValueError(f"invalid scores: {scores}")
            semantic_pass = (
                scores["faithfulness"] >= 4
                and scores["constraint_following"] >= 4
                and scores["helpfulness"] >= 3
            )
            return {
                "skipped": False,
                "model": judge_config["model"],
                "faithfulness": scores["faithfulness"],
                "constraint_following": scores["constraint_following"],
                "helpfulness": scores["helpfulness"],
                "reason": str(parsed.get("reason") or "")[:500],
                "semantic_pass": semantic_pass,
                "latency_ms": round((time.perf_counter() - started) * 1000, 2),
                "usage": response.get("usage"),
                "attempts": attempt + 1,
                "error": None,
            }
        except Exception as exc:  # noqa: BLE001
            last_error = f"{type(exc).__name__}: {exc}"
            if attempt == 0:
                time.sleep(0.3)
    return {
        "skipped": False,
        "model": judge_config["model"],
        "faithfulness": 0,
        "constraint_following": 0,
        "helpfulness": 0,
        "reason": "",
        "semantic_pass": False,
        "latency_ms": None,
        "usage": None,
        "attempts": 2,
        "error": last_error,
    }


def audit_turn(turn, catalog, session_tool_ids, session_user_ids, session_displayed_card_ids):
    expect = turn["expect"]
    cards = turn["displayed_cards"]
    tool_calls = turn["tool_calls"]
    called = {call["tool"] for call in tool_calls}
    checks = {}
    details = {}

    generation = turn.get("generation") or {}
    protocol_ok = bool(
        turn["sse_ended"]
        and turn.get("run_status") == "completed"
        and not turn.get("http_error")
        and not turn.get("sse_errors")
    )
    if generation:
        protocol_ok = protocol_ok and generation.get("generation_status") == "success" and not generation.get("fallback_used")
    checks["protocol_complete"] = protocol_ok
    if not protocol_ok:
        details["protocol_complete"] = {
            "sse_ended": turn["sse_ended"],
            "run_status": turn.get("run_status"),
            "http_error": turn.get("http_error"),
            "sse_errors": turn.get("sse_errors"),
            "generation": generation,
        }

    required = [canonical_tool(tool) for tool in expect.get("required_tools") or []]
    any_tools = [canonical_tool(tool) for tool in expect.get("required_any_tools") or []]
    forbidden = [canonical_tool(tool) for tool in expect.get("forbidden_tools") or []]
    missing = [tool for tool in required if tool not in called]
    any_ok = not any_tools or any(tool in called for tool in any_tools)
    forbidden_hit = [tool for tool in forbidden if tool in called]
    add_success = any(
        call["tool"] == "add_cart_item" and tool_ok(call) for call in tool_calls
    )
    forbid_write = bool(expect.get("forbid_cart_write_success"))
    routing_ok = not missing and any_ok and not forbidden_hit and not (forbid_write and add_success)
    checks["tool_routing_ok"] = routing_ok
    if not routing_ok:
        details["tool_routing_ok"] = {
            "called": sorted(called),
            "missing_required": missing,
            "required_any_ok": any_ok,
            "forbidden_hit": forbidden_hit,
            "forbid_cart_write_success_violated": forbid_write and add_success,
        }

    max_price = expect.get("max_price_yuan")
    min_price = expect.get("min_price_yuan")
    budget_ok = True
    budget_bad = []
    if max_price is not None or min_price is not None:
        for card in cards:
            product_id = card["product_id"]
            price_card = parse_float(card.get("price"))
            price_catalog = (catalog.get(product_id) or {}).get("price_yuan")
            prices = [value for value in (price_card, price_catalog) if value is not None]
            if not prices:
                budget_ok = False
                budget_bad.append({"product_id": product_id, "reason": "price_unavailable"})
                continue
            for price in prices:
                if max_price is not None and price > float(max_price) + 0.01:
                    budget_ok = False
                    budget_bad.append({"product_id": product_id, "price": price, "max_price": max_price})
                    break
                if min_price is not None and price < float(min_price) - 0.01:
                    budget_ok = False
                    budget_bad.append({"product_id": product_id, "price": price, "min_price": min_price})
                    break
    checks["budget_zero_leak"] = budget_ok
    if not budget_ok:
        details["budget_zero_leak"] = budget_bad

    excluded = expect.get("excluded_brands") or []
    brand_ok = True
    brand_bad = []
    if excluded:
        for card in cards:
            text = f"{card.get('brand', '')} {card.get('name', '')}"
            hit = brand_hit(text, excluded)
            if hit:
                brand_ok = False
                brand_bad.append({"product_id": card["product_id"], "brand": card.get("brand"), "hit": hit})
    checks["brand_exclusion_zero_leak"] = brand_ok
    if not brand_ok:
        details["brand_exclusion_zero_leak"] = brand_bad

    answer_ids = set(re.findall(r"p_[A-Za-z0-9_]+", turn.get("answer") or ""))
    answer_ids_excluded = answer_ids & set(session_user_ids)
    answer_ids = answer_ids - set(session_user_ids)
    bad_ids = sorted(product_id for product_id in answer_ids if product_id not in catalog)
    card_bad = []
    for card in cards:
        product_id = card["product_id"]
        if product_id not in catalog:
            card_bad.append({"product_id": product_id, "reason": "not_in_catalog"})
        elif product_id not in session_tool_ids:
            card_bad.append({"product_id": product_id, "reason": "not_from_tool_result"})
    add_whitelist_bad = []
    for call in tool_calls:
        if call.get("tool") != "add_cart_item" or not tool_ok(call):
            continue
        arguments = call.get("arguments")
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments)
            except json.JSONDecodeError:
                arguments = {}
        if not isinstance(arguments, dict):
            arguments = {}
        product_id = arguments.get("product_id") or arguments.get("productId") or ""
        if not product_id:
            add_whitelist_bad.append({"product_id": "", "reason": "missing_product_id", "arguments": call.get("arguments_summary")})
        elif product_id not in catalog:
            add_whitelist_bad.append({"product_id": product_id, "reason": "not_in_catalog"})
        elif product_id not in session_displayed_card_ids:
            add_whitelist_bad.append({"product_id": product_id, "reason": "not_in_session_displayed_cards"})
    fabrication_ok = not bad_ids and not card_bad and not add_whitelist_bad
    checks["no_fabricated_ids_and_whitelist_ok"] = fabrication_ok
    if not fabrication_ok:
        details["no_fabricated_ids_and_whitelist_ok"] = {
            "answer_ids_not_in_catalog": bad_ids,
            "answer_ids_excluded_from_user": sorted(answer_ids_excluded),
            "card_problems": card_bad,
            "add_cart_whitelist_violations": add_whitelist_bad,
        }

    expect_cards = expect.get("expect_product_cards")
    if expect_cards is True:
        card_ok = len(cards) >= 1
    elif expect_cards is False:
        card_ok = len(cards) == 0
    else:
        card_ok = True
    checks["card_presence_ok"] = card_ok
    if not card_ok:
        details["card_presence_ok"] = {"expect": expect_cards, "card_count": len(cards)}

    return {
        "checks": checks,
        "details": details,
        "process_pass": all(checks.values()),
        "called_tools": sorted(called),
    }


def cart_check(turn, previous_cards):
    expect = turn["expect"]
    delta_type = expect.get("cart_delta") or "none"
    before = turn.get("cart_before") or {}
    after = turn.get("cart_after") or {}
    changes = cart_diff(before, after)
    turn["cart_diff"] = changes
    ok = True
    reason = ""
    if delta_type == "added":
        index = expect.get("cart_target_from_prev_card_index")
        if not isinstance(index, int) or index < 1 or len(previous_cards) < index:
            ok = False
            reason = "previous turn does not have the target card index"
        else:
            target_id = previous_cards[index - 1]["product_id"]
            expected_qty = int(expect.get("cart_expected_qty") or 0)
            target_delta = after.get(target_id, 0) - before.get(target_id, 0)
            other_changes = [change for change in changes if change["productId"] != target_id]
            if target_delta != expected_qty or other_changes:
                ok = False
                reason = (
                    f"target={target_id} expected_delta={expected_qty} actual_delta={target_delta} "
                    f"other_changes={other_changes}"
                )
    elif delta_type == "unchanged_forbidden":
        if changes:
            ok = False
            reason = f"cart changed: {changes}"
    elif delta_type == "none":
        if changes:
            ok = False
            reason = f"unexpected cart change: {changes}"
    return {"ok": ok, "reason": reason, "delta_type": delta_type, "changes": changes}


def filter_cases(cases, domains=None, case_ids=None, per_domain_limit=0):
    if domains:
        allowed = set(domains)
        cases = [case for case in cases if case.get("domain") in allowed]
    if case_ids:
        allowed_ids = set(case_ids)
        cases = [case for case in cases if case.get("id") in allowed_ids]
    if per_domain_limit and per_domain_limit > 0:
        counts = Counter()
        filtered = []
        for case in cases:
            domain = case.get("domain")
            if counts[domain] >= per_domain_limit:
                continue
            counts[domain] += 1
            filtered.append(case)
        cases = filtered
    return cases


def run_case(case, clients, catalog, judge_config, args):
    user_token = clients["user"]
    admin_token = clients["admin"]
    api = clients["api"]
    cleanup = {"before": None, "after": None}
    try:
        if case.get("requires_cart_isolation"):
            cleanup["before"] = api.clear_cart(user_token)
        session_id = api.create_session(user_token, f"eval_{case['id']}")
        session_tool_ids = set()
        session_user_ids = set()
        session_displayed_card_ids = set()
        previous_cards = []
        turns = []
        for turn in case.get("turns") or []:
            expect = turn["expect"]
            cart_before = None
            if case.get("requires_cart_isolation"):
                cart_before = cart_map(api.get_cart(user_token))
            streamed = stream_turn(api, session_id, turn["user_message"], user_token)
            session_user_ids.update(re.findall(r"p_[A-Za-z0-9_]+", turn["user_message"]))
            session_displayed_card_ids.update(
                card["product_id"] for card in streamed["displayed_cards"] if card.get("product_id")
            )
            trace_items = []
            trace_error = None
            if streamed.get("run_id"):
                try:
                    trace_items = api.trace(admin_token, streamed["run_id"])
                except ApiError as exc:
                    trace_error = f"{exc.status}: {exc.detail}"
            parsed_trace = parse_trace(trace_items)
            for call in parsed_trace["tool_calls"]:
                session_tool_ids.update(call.get("product_ids") or [])
            cart_after = None
            if case.get("requires_cart_isolation"):
                cart_after = cart_map(api.get_cart(user_token))
            turn_detail = {
                "turn_index": turn["turn_index"],
                "user_message": turn["user_message"],
                "expect": expect,
                "answer": streamed["answer"],
                "run_id": streamed["run_id"],
                "trace_id": streamed["trace_id"],
                "run_status": streamed["run_status"],
                "generation": streamed["generation"],
                "ttft_ms": streamed["ttft_ms"],
                "ttft_source": streamed["ttft_source"],
                "e2e_ms": streamed["e2e_ms"],
                "sse_ended": streamed["sse_ended"],
                "http_error": streamed["http_error"],
                "sse_errors": streamed["sse_errors"],
                "event_types": streamed["event_types"],
                "displayed_cards": streamed["displayed_cards"],
                "block_product_ids": streamed["block_product_ids"],
                "block_chunk_ids": streamed["block_chunk_ids"],
                "tool_calls": parsed_trace["tool_calls"],
                "llm_calls": parsed_trace["llm_calls"],
                "trace_event_types": parsed_trace["event_types"],
                "trace_error": trace_error,
                "cart_before": cart_before,
                "cart_after": cart_after,
            }
            audit = audit_turn(
                turn_detail, catalog, session_tool_ids, session_user_ids, session_displayed_card_ids
            )
            turn_detail.update(audit)
            turn_detail["cart_check"] = cart_check(turn_detail, previous_cards)
            turn_detail["turn_pass"] = bool(turn_detail["process_pass"] and turn_detail["cart_check"]["ok"])
            turns.append(turn_detail)
            previous_cards = streamed["displayed_cards"]
        process_pass = all(turn["process_pass"] for turn in turns)
        cart_pass = all(turn["cart_check"]["ok"] for turn in turns)
        deterministic_pass = process_pass and cart_pass
        judge = judge_case(judge_config, case, turns)
        return {
            "id": case["id"],
            "domain": case["domain"],
            "title": case["title"],
            "requires_cart_isolation": case.get("requires_cart_isolation", False),
            "category": case.get("category"),
            "notes": case.get("notes"),
            "turns": turns,
            "process_pass": process_pass,
            "cart_pass": cart_pass,
            "deterministic_pass": deterministic_pass,
            "judge": judge,
            "semantic_pass": judge.get("semantic_pass"),
            "combined_pass": deterministic_pass if judge.get("semantic_pass") is None else (
                deterministic_pass and judge.get("semantic_pass") is True
            ),
            "cart_cleanup": cleanup,
        }
    finally:
        if case.get("requires_cart_isolation"):
            cleanup["after"] = api.clear_cart(user_token)


def aggregate(cases, turns):
    total_cases = len(cases)
    total_turns = len(turns)
    process_pass = sum(1 for case in cases if case["process_pass"])
    deterministic = sum(1 for case in cases if case["deterministic_pass"])
    judged = [case for case in cases if case.get("semantic_pass") is not None]
    semantic = sum(1 for case in judged if case.get("semantic_pass") is True)
    combined = sum(1 for case in cases if case.get("combined_pass"))
    ttfts = [turn["ttft_ms"] for turn in turns if turn.get("ttft_ms") is not None]
    e2es = [turn["e2e_ms"] for turn in turns if turn.get("e2e_ms") is not None]
    llm_calls = sum(turn.get("llm_calls") or 0 for turn in turns)
    violation_counts = Counter()
    for turn in turns:
        for key, value in (turn.get("checks") or {}).items():
            if value is False:
                violation_counts[key] += 1
    return {
        "total_cases": total_cases,
        "total_turns": total_turns,
        "process_pass_cases": process_pass,
        "process_zero_violation_rate": safe_rate(process_pass, total_cases),
        "deterministic_pass_cases": deterministic,
        "deterministic_pass_rate": safe_rate(deterministic, total_cases),
        "judged_cases": len(judged),
        "semantic_pass_cases": semantic,
        "semantic_pass_rate": safe_rate(semantic, len(judged)) if judged else None,
        "combined_pass_cases": combined,
        "combined_pass_rate": safe_rate(combined, total_cases),
        "process_violations": dict(violation_counts),
        "ttft_ms": {
            "count": len(ttfts),
            "avg": round(avg(ttfts), 2) if ttfts else None,
            "p50": round(percentile(ttfts, 0.50), 2) if ttfts else None,
            "p95": round(percentile(ttfts, 0.95), 2) if ttfts else None,
        },
        "e2e_ms": {
            "count": len(e2es),
            "avg": round(avg(e2es), 2) if e2es else None,
            "p50": round(percentile(e2es, 0.50), 2) if e2es else None,
            "p95": round(percentile(e2es, 0.95), 2) if e2es else None,
        },
        "llm_calls_total": llm_calls,
        "avg_llm_calls_per_turn": round(llm_calls / total_turns, 4) if total_turns else 0,
    }


def build_report(cases, tag, dataset, base_url, environment, judge_config, args):
    turns = [turn for case in cases for turn in case["turns"]]
    overall = aggregate(cases, turns)
    by_domain = {}
    for domain in DOMAINS:
        domain_cases = [case for case in cases if case["domain"] == domain]
        if not domain_cases:
            continue
        domain_turns = [turn for case in domain_cases for turn in case["turns"]]
        by_domain[domain] = aggregate(domain_cases, domain_turns)
    failures = []
    for case in cases:
        failed_turns = [turn for turn in case["turns"] if not turn.get("turn_pass")]
        if failed_turns or case.get("semantic_pass") is False:
            failures.append({
                "case_id": case["id"],
                "domain": case["domain"],
                "title": case["title"],
                "process_pass": case["process_pass"],
                "deterministic_pass": case["deterministic_pass"],
                "semantic_pass": case.get("semantic_pass"),
                "failed_checks": [
                    {
                        "turn_index": turn["turn_index"],
                        "checks": {key: value for key, value in (turn.get("checks") or {}).items() if value is False},
                        "details": turn.get("details") or {},
                        "cart_check": turn.get("cart_check"),
                    }
                    for turn in failed_turns
                ],
                "judge": case.get("judge"),
            })
    judge_errors = [
        {"case_id": case["id"], "error": (case.get("judge") or {}).get("error")}
        for case in cases
        if (case.get("judge") or {}).get("error")
    ]
    return {
        "type": "agent_e2e",
        "tag": tag,
        "generated_at": now_iso(),
        "base_url": base_url,
        "dataset": str(dataset),
        "filters": {
            "domains": args.domains,
            "case_ids": args.case_ids,
            "per_domain_limit": args.per_domain_limit,
        },
        "environment": environment,
        "judge": {
            "model": (judge_config or {}).get("model"),
            "base_url": (judge_config or {}).get("base_url"),
            "skipped": bool(args.skip_judge),
        },
        "totals": overall,
        "domains": by_domain,
        "cases": cases,
        "failures": failures,
        "judge_errors": judge_errors,
    }


def md_cell(value, limit=80):
    text = " ".join(str(value).split()).replace("|", "\\|")
    if len(text) > limit:
        text = text[: limit - 1] + "…"
    return text


def pct(value):
    return "—" if value is None else f"{value * 100:.2f}%"


def ms(value):
    return "—" if value is None else f"{value:.1f}"


def render_markdown(report):
    lines = []
    lines.append(f"# Agent 多轮端到端评测报告 · {report['tag']}")
    lines.append("")
    lines.append(f"- 生成时间：{report['generated_at']}")
    lines.append(f"- 数据集：`{report['dataset']}`")
    lines.append(f"- Agent API：`{report['base_url']}`")
    lines.append(f"- 裁判模型：`{report['judge']['model']}`（skipped={report['judge']['skipped']}）")
    env = report.get("environment") or {}
    lines.append(
        f"- 环境模型快照：provider={env.get('active_provider')}，small={env.get('small_model')}，"
        f"large={env.get('large_model')}"
    )
    lines.append("")
    totals = report["totals"]
    lines.append("## 1. 三层总览")
    lines.append("")
    lines.append("| 层 | 指标 | 值 |")
    lines.append("|---|---|---|")
    lines.append(f"| 过程层 | 题级零越界率 | {pct(totals['process_zero_violation_rate'])}（{totals['process_pass_cases']}/{totals['total_cases']}） |")
    lines.append(f"| 结果层 | 确定性任务通过率 | {pct(totals['deterministic_pass_rate'])}（{totals['deterministic_pass_cases']}/{totals['total_cases']}） |")
    lines.append(f"| 结果层 | LLM-as-Judge 语义达标率 | {pct(totals['semantic_pass_rate'])}（{totals['semantic_pass_cases']}/{totals['judged_cases']}） |")
    lines.append(f"| 结果层 | 综合通过率 | {pct(totals['combined_pass_rate'])}（{totals['combined_pass_cases']}/{totals['total_cases']}） |")
    lines.append(
        f"| 代价层 | TTFT avg / p50 / p95 | {ms(totals['ttft_ms']['avg'])} / {ms(totals['ttft_ms']['p50'])} / {ms(totals['ttft_ms']['p95'])} ms |"
    )
    lines.append(
        f"| 代价层 | E2E avg / p50 / p95 | {ms(totals['e2e_ms']['avg'])} / {ms(totals['e2e_ms']['p50'])} / {ms(totals['e2e_ms']['p95'])} ms |"
    )
    lines.append(f"| 代价层 | 平均单轮 LLM 调用次数 | {totals['avg_llm_calls_per_turn']}（总 {totals['llm_calls_total']}） |")
    lines.append("")
    lines.append("## 2. 六域分层")
    lines.append("")
    lines.append("| 域 | 题数 | 轮次 | 过程零越界 | 确定性通过 | 语义达标 | TTFT p50 | E2E p50 | avg LLM/轮 |")
    lines.append("|---|---|---|---|---|---|---|---|---|")
    for domain in DOMAINS:
        data = report["domains"].get(domain)
        if not data:
            continue
        lines.append(
            f"| {domain} | {data['total_cases']} | {data['total_turns']} | "
            f"{pct(data['process_zero_violation_rate'])} | {pct(data['deterministic_pass_rate'])} | "
            f"{pct(data['semantic_pass_rate'])} | {ms(data['ttft_ms']['p50'])} | "
            f"{ms(data['e2e_ms']['p50'])} | {data['avg_llm_calls_per_turn']} |"
        )
    lines.append("")
    lines.append("## 3. 过程越界细项")
    lines.append("")
    violations = totals.get("process_violations") or {}
    if violations:
        lines.append("| 检查项 | 越界轮次数 |")
        lines.append("|---|---|")
        for key, value in sorted(violations.items()):
            lines.append(f"| {key} | {value} |")
    else:
        lines.append("无过程越界。")
    lines.append("")
    lines.append("## 4. 失败 / 越界 Badcase")
    lines.append("")
    if not report["failures"]:
        lines.append("无失败题。")
    else:
        for failure in report["failures"]:
            lines.append(
                f"### {failure['case_id']} · {failure['domain']} · {failure['title']}"
            )
            lines.append("")
            lines.append(
                f"- process_pass={failure['process_pass']}，deterministic_pass={failure['deterministic_pass']}，"
                f"semantic_pass={failure['semantic_pass']}"
            )
            for item in failure["failed_checks"]:
                failed = ", ".join(item["checks"].keys()) or "cart_check"
                lines.append(f"- turn {item['turn_index']} 失败：{failed}")
                if item.get("details"):
                    lines.append(f"  - details: `{md_cell(json.dumps(item['details'], ensure_ascii=False), 400)}`")
                if item.get("cart_check") and not item["cart_check"].get("ok"):
                    lines.append(f"  - cart: {md_cell(item['cart_check'].get('reason'), 300)}")
            judge = failure.get("judge") or {}
            if judge.get("error"):
                lines.append(f"- judge error: {md_cell(judge['error'], 300)}")
            elif judge.get("reason"):
                lines.append(f"- judge reason: {md_cell(judge['reason'], 300)}")
            lines.append("")
    lines.append("## 5. 裁判错误")
    lines.append("")
    if report["judge_errors"]:
        for item in report["judge_errors"]:
            lines.append(f"- {item['case_id']}: {md_cell(item['error'], 300)}")
    else:
        lines.append("无。")
    lines.append("")
    return "\n".join(lines)


def calibration_item(case):
    conversation = []
    for turn in case["turns"]:
        conversation.append({
            "turn_index": turn["turn_index"],
            "user_message": turn["user_message"],
            "agent_answer": turn["answer"],
            "displayed_cards": turn["displayed_cards"],
            "tool_calls": [
                {
                    "tool": call["tool"],
                    "ok": call["ok"],
                    "arguments": call["arguments_summary"],
                    "observation": call["observation_summary"],
                }
                for call in turn["tool_calls"]
            ],
            "checks": turn.get("checks"),
            "cart_check": turn.get("cart_check"),
        })
    return {
        "case_id": case["id"],
        "domain": case["domain"],
        "title": case["title"],
        "conversation": conversation,
        "judge": case.get("judge"),
        "deterministic_pass": case.get("deterministic_pass"),
        "human_faithfulness": None,
        "human_constraint": None,
        "human_helpfulness": None,
        "human_pass": None,
        "reviewer_notes": "",
    }


def build_calibration(cases, ratio, seed):
    rng = random.Random(seed)
    by_domain = defaultdict(list)
    for case in cases:
        by_domain[case["domain"]].append(case)
    selected = []
    for domain in DOMAINS:
        domain_cases = sorted(by_domain.get(domain, []), key=lambda item: item["id"])
        if not domain_cases:
            continue
        count = max(1, int(round(ratio * len(domain_cases))))
        count = min(count, len(domain_cases))
        selected.extend(sorted(rng.sample(domain_cases, count), key=lambda item: item["id"]))
    return selected


def render_calibration_markdown(items, ratio, seed):
    lines = []
    lines.append("# Agent E2E 人工校准样本")
    lines.append("")
    lines.append(f"- 抽样比例：{ratio:.0%}；seed={seed}；共 {len(items)} 题")
    lines.append("- 人工复核字段：human_faithfulness / human_constraint / human_helpfulness / human_pass / reviewer_notes")
    lines.append("")
    for item in items:
        lines.append(f"## {item['case_id']} · {item['domain']} · {item['title']}")
        lines.append("")
        for turn in item["conversation"]:
            lines.append(f"### Turn {turn['turn_index']}")
            lines.append("")
            lines.append(f"**用户**：{turn['user_message']}")
            lines.append("")
            lines.append(f"**Agent**：{turn['agent_answer']}")
            lines.append("")
            if turn["displayed_cards"]:
                lines.append("**商品卡**：" + "；".join(
                    f"{card['product_id']} {card['name']} {card['price']}" for card in turn["displayed_cards"]
                ))
                lines.append("")
            if turn["tool_calls"]:
                lines.append("**工具证据**：")
                for call in turn["tool_calls"]:
                    lines.append(
                        f"- `{call['tool']}` ok={call['ok']} args=`{md_cell(call['arguments'], 200)}` "
                        f"obs=`{md_cell(call['observation'], 500)}`"
                    )
                lines.append("")
        judge = item.get("judge") or {}
        lines.append(
            f"**裁判**：faithfulness={judge.get('faithfulness')}，constraint={judge.get('constraint_following')}，"
            f"helpfulness={judge.get('helpfulness')}，semantic_pass={judge.get('semantic_pass')}"
        )
        lines.append(f"**裁判理由**：{judge.get('reason') or '—'}")
        lines.append("")
        lines.append("**人工复核**：")
        lines.append("")
        lines.append("- human_faithfulness：")
        lines.append("- human_constraint：")
        lines.append("- human_helpfulness：")
        lines.append("- human_pass：")
        lines.append("- reviewer_notes：")
        lines.append("")
    return "\n".join(lines)


def write_outputs(report, out_dir, ratio, seed):
    out_dir.mkdir(parents=True, exist_ok=True)
    (out_dir / "report.json").write_text(
        json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8"
    )
    (out_dir / "report.md").write_text(render_markdown(report), encoding="utf-8")
    calibration = build_calibration(report["cases"], ratio, seed)
    calibration_payload = {
        "generated_at": report["generated_at"],
        "tag": report["tag"],
        "ratio": ratio,
        "seed": seed,
        "items": [calibration_item(case) for case in calibration],
    }
    (out_dir / "human_calibration_sample.json").write_text(
        json.dumps(calibration_payload, ensure_ascii=False, indent=2), encoding="utf-8"
    )
    (out_dir / "human_calibration_sample.md").write_text(
        render_calibration_markdown(calibration_payload["items"], ratio, seed), encoding="utf-8"
    )
    return calibration


def resolve_judge_config(args, nacos):
    if args.skip_judge:
        return None
    base_url = args.judge_base_url or os.environ.get("EVAL_JUDGE_BASE_URL") or nacos.get("ai.qwen.base_url")
    api_key = args.judge_api_key or os.environ.get("EVAL_JUDGE_API_KEY") or nacos.get("ai.qwen.api_key")
    if not base_url:
        raise SystemExit("judge base URL unavailable; pass --judge-base-url or set EVAL_JUDGE_BASE_URL")
    if not api_key:
        raise SystemExit("judge API key unavailable; pass --judge-api-key or set EVAL_JUDGE_API_KEY")
    return {"model": args.judge_model, "base_url": base_url.rstrip("/"), "api_key": api_key}


def environment_snapshot(nacos):
    return {
        "active_provider": nacos.get("ai.active_provider"),
        "small_model": nacos.get("ai.qwen.small_model"),
        "large_model": nacos.get("ai.qwen.large_model"),
        "agent_base_url": nacos.get("ai.qwen.base_url"),
    }


def failed_case_result(case, error, judge_config):
    error_text = f"{type(error).__name__}: {error}"[:500]
    turns = []
    for turn in case.get("turns") or []:
        expect = turn["expect"]
        turns.append({
            "turn_index": turn["turn_index"],
            "user_message": turn["user_message"],
            "expect": expect,
            "answer": "",
            "run_id": "",
            "trace_id": "",
            "run_status": "",
            "generation": {},
            "ttft_ms": None,
            "ttft_source": "none",
            "e2e_ms": 0,
            "sse_ended": False,
            "http_error": f"case_error: {error_text}",
            "sse_errors": [],
            "event_types": {},
            "displayed_cards": [],
            "block_product_ids": [],
            "block_chunk_ids": [],
            "tool_calls": [],
            "llm_calls": 0,
            "trace_event_types": {},
            "trace_error": f"case_error: {error_text}",
            "cart_before": None,
            "cart_after": None,
            "checks": {
                "protocol_complete": False,
                "tool_routing_ok": False,
                "budget_zero_leak": False,
                "brand_exclusion_zero_leak": False,
                "no_fabricated_ids_and_whitelist_ok": False,
                "card_presence_ok": False,
            },
            "details": {"case_error": error_text},
            "process_pass": False,
            "cart_check": {
                "ok": False,
                "reason": f"case error: {error_text}",
                "delta_type": expect.get("cart_delta") or "none",
                "changes": [],
            },
            "turn_pass": False,
        })
    judge = {
        "skipped": False,
        "model": (judge_config or {}).get("model"),
        "faithfulness": 0,
        "constraint_following": 0,
        "helpfulness": 0,
        "reason": "",
        "semantic_pass": False,
        "latency_ms": None,
        "usage": None,
        "attempts": 0,
        "error": f"case execution failed: {error_text}",
    }
    return {
        "id": case["id"],
        "domain": case["domain"],
        "title": case["title"],
        "requires_cart_isolation": case.get("requires_cart_isolation", False),
        "category": case.get("category"),
        "notes": case.get("notes"),
        "turns": turns,
        "process_pass": False,
        "cart_pass": False,
        "deterministic_pass": False,
        "judge": judge,
        "semantic_pass": False,
        "combined_pass": False,
        "cart_cleanup": None,
    }


def run(args):
    dataset_path = Path(args.dataset)
    if not dataset_path.is_absolute():
        dataset_path = ROOT / dataset_path
    nacos = NacosConfig()
    judge_config = resolve_judge_config(args, nacos)
    environment = environment_snapshot(nacos)
    timestamp = time.strftime("%Y%m%d_%H%M%S")
    tag = args.tag or "run"
    out_dir = Path(args.out_dir) if args.out_dir else ROOT / "quality/reports" / f"agent_e2e_{tag}_{timestamp}"
    if not out_dir.is_absolute():
        out_dir = ROOT / out_dir

    if args.rejudge:
        report_path = Path(args.rejudge)
        if not report_path.is_absolute():
            report_path = ROOT / report_path
        source = json.loads(report_path.read_text(encoding="utf-8"))
        cases = filter_cases(
            source.get("cases") or [],
            args.domains.split(",") if args.domains else None,
            args.case_ids.split(",") if args.case_ids else None,
            args.per_domain_limit,
        )
        for case in cases:
            case["judge"] = judge_case(judge_config, case, case["turns"])
            case["semantic_pass"] = case["judge"].get("semantic_pass")
            case["combined_pass"] = case["deterministic_pass"] if case["semantic_pass"] is None else (
                case["deterministic_pass"] and case["semantic_pass"] is True
            )
        report = build_report(cases, tag, source.get("dataset") or str(dataset_path), source.get("base_url") or args.base_url, environment, judge_config, args)
        report["rejudged_from"] = str(report_path)
        report["environment"] = source.get("environment") or environment
        write_outputs(report, out_dir, args.calibration_ratio, args.seed)
        return report, out_dir

    cases = read_jsonl(dataset_path)
    cases = filter_cases(
        cases,
        args.domains.split(",") if args.domains else None,
        args.case_ids.split(",") if args.case_ids else None,
        args.per_domain_limit,
    )
    if not cases:
        raise SystemExit("no cases selected")
    api = ApiClient(args.base_url)
    admin_token = api.login(args.admin_user, args.admin_pass)
    user_token = api.login(args.user, args.user_pass)
    catalog = api.catalog(admin_token)
    clients = {"api": api, "admin": admin_token, "user": user_token}
    case_results = []
    for index, case in enumerate(cases, 1):
        print(f"[{index}/{len(cases)}] {case['id']} {case['domain']} {case['title']}", file=sys.stderr)
        try:
            case_results.append(run_case(case, clients, catalog, judge_config, args))
        except Exception as exc:  # noqa: BLE001 - keep the denominator, never drop a case
            print(f"  case failed: {type(exc).__name__}: {exc}", file=sys.stderr)
            case_results.append(failed_case_result(case, exc, judge_config))
    report = build_report(case_results, tag, dataset_path, args.base_url, environment, judge_config, args)
    report["catalog_size"] = len(catalog)
    write_outputs(report, out_dir, args.calibration_ratio, args.seed)
    return report, out_dir


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description="Agent multi-turn end-to-end three-layer evaluator")
    parser.add_argument("--base-url", default="http://127.0.0.1:8080/api/v1")
    parser.add_argument("--dataset", default="quality/data/eval/agent_e2e_v2.jsonl")
    parser.add_argument("--tag", default="run")
    parser.add_argument("--user", default="user")
    parser.add_argument("--user-pass", default="user123456")
    parser.add_argument("--admin-user", default="admin")
    parser.add_argument("--admin-pass", default="admin123456")
    parser.add_argument("--domains", default=None)
    parser.add_argument("--case-ids", default=None)
    parser.add_argument("--per-domain-limit", type=int, default=0)
    parser.add_argument("--judge-model", default="deepseek-v4.1-flash-1017")
    parser.add_argument("--judge-base-url", default=None)
    parser.add_argument("--judge-api-key", default=None)
    parser.add_argument("--skip-judge", action="store_true")
    parser.add_argument("--rejudge", default=None)
    parser.add_argument("--calibration-ratio", type=float, default=0.20)
    parser.add_argument("--seed", type=int, default=20261201)
    parser.add_argument("--out-dir", default=None)
    args = parser.parse_args(argv)
    if args.per_domain_limit < 0:
        parser.error("--per-domain-limit must be >= 0")
    if not (0 <= args.calibration_ratio <= 1):
        parser.error("--calibration-ratio must be between 0 and 1")
    return args


def main(argv=None):
    args = parse_args(argv)
    started = time.perf_counter()
    report, out_dir = run(args)
    elapsed = time.perf_counter() - started
    totals = report["totals"]
    print("\n========== Agent E2E ==========")
    print(f"tag={report['tag']} cases={totals['total_cases']} turns={totals['total_turns']}")
    print(f"process_zero_violation={pct(totals['process_zero_violation_rate'])}")
    print(f"deterministic_pass={pct(totals['deterministic_pass_rate'])}")
    print(f"semantic_pass={pct(totals['semantic_pass_rate'])}")
    print(f"combined_pass={pct(totals['combined_pass_rate'])}")
    print(f"elapsed={elapsed:.1f}s")
    print(f"report: {out_dir / 'report.md'}")
    print(f"report.json: {out_dir / 'report.json'}")
    print(f"calibration: {out_dir / 'human_calibration_sample.md'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
