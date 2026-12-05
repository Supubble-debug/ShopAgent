#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""商品检索 / 大模型重排 4 组消融量化评测。

仅使用 Python 3.9+ 标准库。四组实验在同一批题集上顺序执行：

  1_lexical_only         纯词法召回
  2_vector_only          纯向量召回
  3_hybrid_no_rerank     混合召回，无重排
  4_hybrid_model_rerank  混合召回 + 大模型重排

统计口径：分母固定为本次运行的全部有效用例；单题请求异常、HTTP 非 200、
响应 ok != true 一律记 error，所有检索指标按 0 计入，绝不从分母剔除。

用法示例：
  python3 quality/evals/eval_product_rerank_ablation.py --limit 5
  python3 quality/evals/eval_product_rerank_ablation.py --rerank-model qwen3.7-rerank

脚本启动时读取并记录 7 个配置键的原始值，并在 finally 中无条件恢复，
因此评测成功、报错或 Ctrl-C 中断都不会把运行时配置留在消融状态。
"""

from __future__ import annotations

import argparse
import json
import math
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import Counter
from datetime import datetime
from pathlib import Path

# 需要快照 / 恢复的运行时配置键。
CONFIG_KEYS = [
    "retrieval.keyword.enabled",
    "retrieval.vector.enabled",
    "retrieval.product.rerank.enabled",
    "retrieval.product.rerank.model_enabled",
    "retrieval.product.rerank.model",
    "retrieval.product.rerank.fallback_rule_enabled",
    "retrieval.product.llm_filter.enabled",
]

# 键不存在时的默认值（与后端默认配置保持一致）。
DEFAULT_CONFIG_VALUES = {
    "retrieval.keyword.enabled": "true",
    "retrieval.vector.enabled": "true",
    "retrieval.product.rerank.enabled": "true",
    "retrieval.product.rerank.model_enabled": "true",
    "retrieval.product.rerank.model": "qwen3-vl-rerank",
    "retrieval.product.rerank.fallback_rule_enabled": "true",
    "retrieval.product.llm_filter.enabled": "false",
}

STRING_CONFIG_KEYS = {"retrieval.product.rerank.model"}

GROUP_3 = "3_hybrid_no_rerank"
GROUP_4 = "4_hybrid_model_rerank"

RETRY_LIMIT = 5  # HTTP 429 最多重试 5 次

# Nacos 配置读存在短暂缓存：连续 PATCH 后立即回读可能拿到旧值，下一次
# Upsert 的 read-modify-write 会把它重新写回，导致刚下发的键丢失。
# 逐键留出落盘/回读间隔，并在回读不一致时整组重发。
CONFIG_PATCH_SETTLE_SECONDS = 1.0

# 连续网络层失败（连接拒绝 / 超时）达到该值就中止，避免服务不可用时空转数小时。
MAX_CONSECUTIVE_TRANSPORT_ERRORS = 10


class ApiError(Exception):
    """带 HTTP 状态码的请求异常。status == 0 表示网络层失败。"""

    def __init__(self, path: str, status: int, detail: str):
        self.path = path
        self.status = status
        self.detail = detail
        super().__init__(f"{path} -> {status}: {detail}")


def default_value_type(key: str) -> str:
    return "string" if key in STRING_CONFIG_KEYS else "bool"


def safe_div(numerator: float, denominator: int) -> float:
    return float(numerator) / denominator if denominator else 0.0


def percentile(sorted_values, p: float) -> float:
    """nearest-rank 百分位，与 quality/evals/run_product_search_eval.mjs 口径一致。"""
    if not sorted_values:
        return 0.0
    index = min(len(sorted_values) - 1, int(math.ceil(len(sorted_values) * p)) - 1)
    return float(sorted_values[max(0, index)])


def first_rank(product_ids, expected_ids) -> int:
    """命中 expected 中任一商品的首次名次（1-based）；未命中返回 0。"""
    if not expected_ids:
        return 0
    expected = {str(item) for item in expected_ids}
    for index, product_id in enumerate(product_ids):
        if str(product_id) in expected:
            return index + 1
    return 0


def constraints_from_case(item):
    """与 quality/evals/run_product_search_eval.mjs 的 constraintsFromCase 对齐。"""
    metadata = item.get("metadata") or {}
    constraints = {"brands": [], "terms": [], "categories": []}
    if metadata.get("brand"):
        constraints["brands"].append(metadata["brand"])
    if metadata.get("sub_category"):
        constraints["categories"].append(metadata["sub_category"])
    if item.get("category"):
        constraints["categories"].append(item["category"])
    return constraints


def load_cases(path: str, limit: int):
    """读取 JSONL，返回 (有效用例, 无效行数, 原始行数)。"""
    cases = []
    invalid = 0
    raw = 0
    with open(path, "r", encoding="utf-8") as handle:
        for line in handle:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            raw += 1
            item = json.loads(line)
            expected = item.get("expected_product_ids") or []
            if not item.get("query") or not isinstance(expected, list) or not expected:
                invalid += 1
                continue
            item["expected_product_ids"] = [str(value) for value in expected]
            cases.append(item)
    if limit > 0:
        cases = cases[:limit]
    return cases, invalid, raw


def build_groups(rerank_model: str):
    """4 组标准消融配置，顺序固定。"""
    return [
        (
            "1_lexical_only",
            "纯词法召回",
            {
                "retrieval.keyword.enabled": "true",
                "retrieval.vector.enabled": "false",
                "retrieval.product.rerank.enabled": "false",
                "retrieval.product.llm_filter.enabled": "false",
            },
        ),
        (
            "2_vector_only",
            "纯向量召回",
            {
                "retrieval.keyword.enabled": "false",
                "retrieval.vector.enabled": "true",
                "retrieval.product.rerank.enabled": "false",
                "retrieval.product.llm_filter.enabled": "false",
            },
        ),
        (
            GROUP_3,
            "混合召回（无重排）",
            {
                "retrieval.keyword.enabled": "true",
                "retrieval.vector.enabled": "true",
                "retrieval.product.rerank.enabled": "false",
                "retrieval.product.llm_filter.enabled": "false",
            },
        ),
        (
            GROUP_4,
            "混合召回 + 大模型重排",
            {
                "retrieval.keyword.enabled": "true",
                "retrieval.vector.enabled": "true",
                "retrieval.product.rerank.enabled": "true",
                "retrieval.product.rerank.model_enabled": "true",
                "retrieval.product.rerank.model": rerank_model,
                "retrieval.product.rerank.fallback_rule_enabled": "true",
                "retrieval.product.llm_filter.enabled": "false",
            },
        ),
    ]


def compact_rerank(rerank):
    """只保留审计需要的重排字段，避免把大块证据写进报告。"""
    if not isinstance(rerank, dict):
        return None
    return {
        "enabled": rerank.get("enabled"),
        "provider": rerank.get("provider"),
        "model": rerank.get("model"),
        "fallback": rerank.get("fallback"),
        "error": (rerank.get("error") or "")[:500] or None,
        "model_call_attempted": rerank.get("model_call_attempted"),
        "model_call_succeeded": rerank.get("model_call_succeeded"),
        "input_budget_status": rerank.get("input_budget_status"),
    }


class ApiSession:
    def __init__(self, base_url: str, delay_ms: int):
        self.base_url = base_url.rstrip("/")
        self.delay_ms = delay_ms
        self.token = ""
        self.snapshot = {}

    # ------------------------------------------------------------------ HTTP
    def request(self, path: str, method: str = "GET", payload=None, timeout: float = 180.0):
        url = self.base_url + path
        headers = {"Accept": "application/json"}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        body = None
        if payload is not None:
            body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json; charset=utf-8"

        attempt = 0
        while True:
            request = urllib.request.Request(url, data=body, headers=headers, method=method)
            try:
                with urllib.request.urlopen(request, timeout=timeout) as response:
                    raw = response.read()
                if not raw:
                    return {}
                return json.loads(raw.decode("utf-8"))
            except urllib.error.HTTPError as exc:
                detail = self._read_error_body(exc)
                if exc.code == 429 and attempt < RETRY_LIMIT:
                    wait = min(30.0, 2.0 ** attempt)
                    print(
                        f"  [429] {path} 退避 {wait:.1f}s 后重试 ({attempt + 1}/{RETRY_LIMIT})",
                        file=sys.stderr,
                    )
                    attempt += 1
                    time.sleep(wait)
                    continue
                raise ApiError(path, exc.code, detail)
            except urllib.error.URLError as exc:
                raise ApiError(path, 0, str(exc.reason))
            except OSError as exc:  # socket timeout / connection reset 等
                raise ApiError(path, 0, str(exc))
            except json.JSONDecodeError as exc:
                raise ApiError(path, -1, f"响应不是合法 JSON: {exc}")

    @staticmethod
    def _read_error_body(exc) -> str:
        try:
            return exc.read().decode("utf-8", "replace")[:500].replace("\n", " ")
        except Exception:  # noqa: BLE001 - 错误体读取失败不影响主流程
            return ""

    # ------------------------------------------------------------- 登录 & 配置
    def login(self, username: str, password: str):
        payload = self.request(
            "/auth/login",
            method="POST",
            payload={"username": username, "password": password},
            timeout=30.0,
        )
        token = payload.get("token") or ""
        if not token:
            raise RuntimeError("登录成功但响应中缺少 token")
        self.token = token

    def fetch_all_config_items(self):
        """翻页读取全量配置（page_size 后端上限为 100）。"""
        items = {}
        page = 1
        while True:
            payload = self.request(
                f"/admin/configs?page={page}&page_size=100", timeout=30.0
            )
            page_items = payload.get("items") or []
            for item in page_items:
                key = item.get("config_key")
                if key:
                    items[key] = item
            total = int(payload.get("total") or 0)
            if not page_items or page * 100 >= total:
                break
            page += 1
            if page > 100:  # 防御性上限
                break
        return items

    def config_values(self):
        return {
            key: item.get("config_value", "")
            for key, item in self.fetch_all_config_items().items()
        }

    def snapshot_configs(self):
        items = self.fetch_all_config_items()
        snapshot = {}
        for key in CONFIG_KEYS:
            item = items.get(key)
            if item is None:
                snapshot[key] = {
                    "key": key,
                    "exists": False,
                    "value": DEFAULT_CONFIG_VALUES[key],
                    "value_type": default_value_type(key),
                    "description": "",
                    "masked": False,
                }
            else:
                value = item.get("config_value", "")
                snapshot[key] = {
                    "key": key,
                    "exists": True,
                    "value": value,
                    "value_type": item.get("value_type") or default_value_type(key),
                    "description": item.get("description") or "",
                    "masked": value == "******",
                }
        self.snapshot = snapshot
        return snapshot

    def patch_config(self, key: str, value: str, value_type: str, description: str = ""):
        payload = {
            "value": str(value),
            "value_type": value_type,
            # 显式声明非密钥：retrieval.keyword.enabled 含 "key" 子串，后端会按
            # 密钥处理并脱敏；不显式覆盖会导致快照与恢复值变成 ******。
            "is_secret": False,
        }
        if description:
            payload["description"] = description
        self.request(
            "/admin/configs/" + urllib.parse.quote(key, safe=""),
            method="PATCH",
            payload=payload,
            timeout=30.0,
        )

    def apply_group_config(self, group):
        last_mismatch = []
        for attempt in range(1, 4):
            for key, value in group["config"].items():
                snap = self.snapshot[key]
                value_type = snap["value_type"] if snap["exists"] else default_value_type(key)
                self.patch_config(key, value, value_type, snap.get("description", ""))
                time.sleep(CONFIG_PATCH_SETTLE_SECONDS)
            time.sleep(0.5)
            values = self.config_values()
            last_mismatch = [
                (key, value, values.get(key))
                for key, value in group["config"].items()
                if values.get(key) != value
            ]
            if not last_mismatch:
                return
            print(
                f"  配置回读不一致，重试下发 {attempt}/3: "
                + ", ".join(
                    f"{key}={actual!r}" for key, _, actual in last_mismatch
                ),
                file=sys.stderr,
            )
        detail = ", ".join(
            f"{key}={actual!r}(期望 {expected!r})"
            for key, expected, actual in last_mismatch
        )
        raise RuntimeError(f"配置下发未生效：{detail}")

    def restore_config(self, snapshot):
        """恢复原始配置；原先不存在的键恢复为默认值。"""
        targets = {}
        masked_keys = []
        for key in CONFIG_KEYS:
            snap = snapshot[key]
            if snap["exists"] and not snap["masked"]:
                targets[key] = snap["value"]
            else:
                targets[key] = DEFAULT_CONFIG_VALUES[key]
                if snap["masked"]:
                    masked_keys.append(key)

        errors = {}
        pending = list(CONFIG_KEYS)
        verified = False
        mismatches = []
        for attempt in range(1, 4):
            for key in pending:
                snap = snapshot[key]
                value_type = snap["value_type"] if snap["exists"] else default_value_type(key)
                try:
                    self.patch_config(
                        key, targets[key], value_type, snap.get("description", "")
                    )
                except Exception as exc:  # noqa: BLE001 - 单个键失败不能阻断其余恢复
                    errors[key] = f"{type(exc).__name__}: {exc}"
                time.sleep(CONFIG_PATCH_SETTLE_SECONDS)

            time.sleep(0.5)
            try:
                values = self.config_values()
            except Exception as exc:  # noqa: BLE001
                mismatches = [{"key": "*", "expected": "", "actual": "", "error": str(exc)}]
                pending = list(CONFIG_KEYS)
                continue
            mismatches = [
                {"key": key, "expected": targets[key], "actual": values.get(key)}
                for key in CONFIG_KEYS
                if values.get(key) != targets[key]
            ]
            if not mismatches:
                verified = True
                break
            pending = [item["key"] for item in mismatches if item["key"] != "*"]
            print(
                f"  配置恢复回读不一致，重试 {attempt}/3: "
                + ", ".join(f"{item['key']}={item['actual']!r}" for item in mismatches),
                file=sys.stderr,
            )

        return {
            "attempted": True,
            "targets": targets,
            "masked_keys": masked_keys,
            "errors": [{"key": key, "error": value} for key, value in errors.items()],
            "verified": verified,
            "mismatches": mismatches,
        }

    # ------------------------------------------------------------------ 评测
    def run_case(self, case, group_name: str, top_k: int, use_case_constraints: bool):
        payload = {
            "query": case["query"],
            "limit": top_k,
            # 默认传空约束，避免把数据集 metadata 的真值（brand/sub_category/
            # category）泄露给检索端，保证 4 组在纯 query 条件下公平对比。
            "constraints": constraints_from_case(case)
            if use_case_constraints
            else {"brands": [], "terms": [], "categories": []},
            "rerank_model_enabled": group_name == GROUP_4,
            "llm_filter_enabled": False,
        }
        started = time.perf_counter()
        response = None
        error = None
        transport_error = False
        try:
            response = self.request("/eval/products", method="POST", payload=payload)
        except ApiError as exc:
            if exc.status > 0:
                error = f"http_status_{exc.status}: {exc.detail}"
            elif exc.status == 0:
                error = f"transport_error: {exc.detail}"
            else:
                error = f"invalid_response: {exc.detail}"
            transport_error = exc.status == 0

        wall_ms = int(round((time.perf_counter() - started) * 1000))
        result = {
            "id": case.get("id"),
            "query": case.get("query"),
            "query_type": case.get("query_type") or "unknown",
            "expected_product_ids": case["expected_product_ids"],
            "product_ids": [],
            "status": "error",
            "error": error,
            "transport_error": transport_error,
            "rank": 0,
            "reciprocal_rank": 0.0,
            "duration_ms": wall_ms,
            "wall_ms": wall_ms,
            "candidate_count": 0,
            "relevance_status": None,
            "rerank": None,
        }
        if response is None:
            return result

        product_ids = response.get("product_ids") or []
        if not isinstance(product_ids, list):
            product_ids = []
        result["product_ids"] = [str(product_id) for product_id in product_ids]
        duration = response.get("duration_ms")
        if isinstance(duration, (int, float)) and duration >= 0:
            result["duration_ms"] = int(duration)
        result["candidate_count"] = len(response.get("candidate_product_ids") or [])
        result["relevance_status"] = response.get("relevance_status")
        result["rerank"] = compact_rerank(response.get("rerank"))

        if response.get("ok") is not True:
            message = response.get("message") or ""
            code = ""
            if isinstance(response.get("error"), dict):
                code = response["error"].get("code") or ""
            result["error"] = f"ok_false: {code or message or 'response ok is not true'}"[:300]
            return result

        result["status"] = "ok"
        result["error"] = None
        result["rank"] = first_rank(result["product_ids"], result["expected_product_ids"])
        result["reciprocal_rank"] = 1.0 / result["rank"] if 0 < result["rank"] <= 10 else 0.0
        return result


def summarize(results):
    total = len(results)

    def hits(k: int) -> int:
        return sum(
            1
            for item in results
            if item["status"] == "ok" and 0 < item["rank"] <= k
        )

    durations = sorted(int(item.get("duration_ms") or 0) for item in results)
    return {
        "total": total,
        "errors": sum(1 for item in results if item["status"] != "ok"),
        "hits_at_10": hits(10),
        "recall_at_1": safe_div(hits(1), total),
        "recall_at_3": safe_div(hits(3), total),
        "recall_at_5": safe_div(hits(5), total),
        "recall_at_10": safe_div(hits(10), total),
        "mrr_at_10": safe_div(
            sum(
                1.0 / item["rank"]
                for item in results
                if item["status"] == "ok" and 0 < item["rank"] <= 10
            ),
            total,
        ),
        "avg_ms": safe_div(sum(durations), total),
        "p50_ms": percentile(durations, 0.50),
        "p95_ms": percentile(durations, 0.95),
    }


def group_by_query_type(results):
    buckets = {}
    for item in results:
        buckets.setdefault(item["query_type"], []).append(item)
    return {key: summarize(value) for key, value in sorted(buckets.items())}


def rerank_audit(results, rerank_model: str):
    audit = {
        "rerank_model": rerank_model,
        "total": len(results),
        "request_errors": 0,
        "with_rerank_payload": 0,
        "no_rerank_payload": 0,
        "model_call_attempted": 0,
        "model_rerank_success": 0,
        "fallback": 0,
        "provider_distribution": {},
        "model_distribution": {},
        "error_distribution": {},
        "warning": None,
    }
    providers = Counter()
    models = Counter()
    errors = Counter()

    for item in results:
        if item["status"] != "ok":
            audit["request_errors"] += 1
            continue
        rerank = item.get("rerank")
        if not isinstance(rerank, dict):
            audit["no_rerank_payload"] += 1
            continue
        audit["with_rerank_payload"] += 1
        if rerank.get("model_call_attempted") is True:
            audit["model_call_attempted"] += 1
        if rerank.get("model_call_succeeded") is True and rerank.get("fallback") is not True:
            audit["model_rerank_success"] += 1
        if rerank.get("fallback") is True:
            audit["fallback"] += 1
        providers[rerank.get("provider") or "none"] += 1
        models[rerank.get("model") or "none"] += 1
        if rerank.get("error"):
            errors[rerank["error"]] += 1

    audit["provider_distribution"] = dict(providers)
    audit["model_distribution"] = dict(models)
    audit["error_distribution"] = dict(errors)

    if audit["total"] and audit["model_rerank_success"] == 0:
        if audit["fallback"]:
            audit["warning"] = (
                f"第 4 组大模型重排全部降级：{audit['fallback']} 次 fallback，"
                f"0 次真实大模型重排成功。请检查模型 {rerank_model} 的可用性、"
                "API Key、Base URL 与额度；此结果不能代表大模型重排效果。"
            )
        elif audit["no_rerank_payload"]:
            audit["warning"] = (
                "第 4 组没有任何重排载荷：可能全部题目召回为空，"
                "或 retrieval.product.rerank.enabled 未生效。"
            )
    return audit


def build_case_analysis(groups_payload):
    by_name = {group["name"]: group for group in groups_payload if group["complete"]}
    base = by_name.get(GROUP_3)
    model = by_name.get(GROUP_4)
    analysis = {
        "available": bool(base and model),
        "base_group": GROUP_3,
        "model_group": GROUP_4,
        "positive_total": 0,
        "badcase_total": 0,
        "positives": [],
        "badcases": [],
    }
    if not analysis["available"]:
        return analysis

    base_by_id = {item["id"]: item for item in base["results"]}
    positives, badcases = [], []
    for item in model["results"]:
        before_item = base_by_id.get(item["id"])
        if before_item is None:
            continue
        if before_item["status"] != "ok" or item["status"] != "ok":
            continue
        before = before_item["rank"]
        after = item["rank"]
        # 重排把目标商品从 >3 名（或榜外）拉进 Top-1/Top-3。
        if (before == 0 or before > 3) and 1 <= after <= 3:
            positives.append(
                {
                    "id": item["id"],
                    "query": item["query"],
                    "query_type": item["query_type"],
                    "expected_product_ids": item["expected_product_ids"],
                    "rank_before": before,
                    "rank_after": after,
                    "top_after": item["product_ids"][:5],
                }
            )
        # 重排把原本更靠前的目标商品拉偏（含直接跌出 Top-10）。
        if before >= 1 and (after == 0 or after > before):
            badcases.append(
                {
                    "id": item["id"],
                    "query": item["query"],
                    "query_type": item["query_type"],
                    "expected_product_ids": item["expected_product_ids"],
                    "rank_before": before,
                    "rank_after": after,
                    "top_after": item["product_ids"][:5],
                    "drop": after - before if after > 0 else before + 10,
                }
            )

    positives.sort(key=lambda row: (row["rank_after"], -row["rank_before"]))
    badcases.sort(key=lambda row: row["drop"], reverse=True)
    analysis["positive_total"] = len(positives)
    analysis["badcase_total"] = len(badcases)
    analysis["positives"] = positives[:100]
    analysis["badcases"] = badcases[:100]
    return analysis


# ---------------------------------------------------------------- Markdown
def pct(value) -> str:
    if value is None:
        return "—"
    return f"{float(value) * 100:.2f}%"


def mrr(value) -> str:
    return "—" if value is None else f"{float(value):.4f}"


def ms(value) -> str:
    return "—" if value is None else f"{float(value):.1f}"


def md_cell(value, limit: int = 60) -> str:
    text = " ".join(str(value).split())
    text = text.replace("|", "\\|")
    if len(text) > limit:
        text = text[: limit - 1] + "…"
    return text


def md_table(headers, rows) -> str:
    lines = ["| " + " | ".join(headers) + " |"]
    lines.append("|" + "|".join(["---"] * len(headers)) + "|")
    for row in rows:
        lines.append("| " + " | ".join(str(cell) for cell in row) + " |")
    return "\n".join(lines)


def short_group_name(name: str) -> str:
    return {
        "1_lexical_only": "1 纯词法",
        "2_vector_only": "2 纯向量",
        GROUP_3: "3 混合",
        GROUP_4: "4 混合+模型重排",
    }.get(name, name)


def build_markdown(report):
    groups = report["groups"]
    complete_groups = [group for group in groups if group["complete"]]
    lines = []
    lines.append("# 商品检索与大模型重排 4 组消融评测报告")
    lines.append("")

    if report["status"] != "completed":
        lines.append("> [!WARNING]")
        lines.append(f"> 本次评测未完整完成：{report.get('failure') or '未知原因'}")
        lines.append("> 下方分组指标只覆盖已完成部分，请勿直接用于效果结论。")
        lines.append("")

    rerank_warning = None
    for group in groups:
        if group["name"] == GROUP_4 and group.get("rerank_audit"):
            rerank_warning = group["rerank_audit"].get("warning")
    if rerank_warning:
        lines.append("> [!WARNING]")
        lines.append(f"> **大模型重排告警**：{rerank_warning}")
        lines.append("")

    restore_check = report.get("config_restore") or {}
    if restore_check.get("attempted") and not restore_check.get("verified"):
        lines.append("> [!WARNING]")
        lines.append(
            "> **配置恢复未通过校验**，运行时可能残留消融配置，请手动核对后再使用系统。"
        )
        lines.append("")

    lines.append(f"- 生成时间：{report['generated_at']}")
    lines.append(f"- 数据集：`{report['dataset']}`")
    lines.append(
        f"- 有效用例：{report['total_cases']}（原始 {report['dataset_raw_cases']} 行，"
        f"无效 {report['dataset_invalid_cases']} 行）；本次运行 {report['mode']}"
    )
    lines.append(f"- Top-K：{report['top_k']}；请求间隔：{report['delay_ms']}ms")
    lines.append(f"- 重排模型：`{report['rerank_model']}`")
    lines.append(
        f"- use_case_constraints：{str(bool(report['use_case_constraints'])).lower()}"
        "（false 时仅用 query，不向检索传 metadata 真值约束；"
        "true 时使用 dataset 的 brand/sub_category/category）"
    )
    lines.append(
        "- 统计口径：分母固定为本次运行全部有效用例；请求异常、HTTP 非 200、"
        "`ok != true` 记 error，Recall 与 MRR 全部记 0，**不剔除**。"
    )
    lines.append("")

    # 1. 配置快照
    lines.append("## 1. 配置快照与自动恢复")
    lines.append("")
    snapshot = report["config_snapshot"]
    restore = report["config_restore"] or {}
    targets = restore.get("targets") or {}
    error_keys = {item.get("key") for item in restore.get("errors") or []}
    rows = []
    for key in CONFIG_KEYS:
        snap = snapshot[key]
        if not snap["exists"]:
            original = "（不存在）"
        elif snap["masked"]:
            original = "******（脱敏，按默认恢复）"
        else:
            original = snap["value"]
        if key in error_keys:
            status = "恢复失败"
        elif restore.get("verified"):
            status = "已恢复并校验"
        elif key in targets:
            status = "已下发，校验未确认"
        else:
            status = "未执行"
        rows.append([f"`{key}`", md_cell(original, 40), md_cell(targets.get(key, "—"), 40), status])
    lines.append(md_table(["配置键", "原值", "恢复值", "状态"], rows))
    lines.append("")
    if restore.get("masked_keys"):
        lines.append(
            f"> 注意：{', '.join(restore['masked_keys'])} 原值被接口脱敏，已按默认值恢复。"
        )
        lines.append("")
    if restore.get("errors"):
        lines.append("恢复过程中出现的错误：")
        for item in restore["errors"]:
            lines.append(f"- `{item.get('key')}`：{item.get('error')}")
        lines.append("")

    # 2. 汇总对比
    lines.append("## 2. 四组汇总对比")
    lines.append("")
    rows = []
    for group in complete_groups:
        summary = group["summary"]
        rows.append(
            [
                short_group_name(group["name"]),
                summary["total"],
                summary["errors"],
                pct(summary["recall_at_1"]),
                pct(summary["recall_at_3"]),
                pct(summary["recall_at_5"]),
                pct(summary["recall_at_10"]),
                mrr(summary["mrr_at_10"]),
                ms(summary["avg_ms"]),
                ms(summary["p50_ms"]),
                ms(summary["p95_ms"]),
            ]
        )
    lines.append(
        md_table(
            [
                "组别",
                "有效题数",
                "错误数",
                "Recall@1",
                "Recall@3",
                "Recall@5",
                "Recall@10",
                "MRR@10",
                "avg(ms)",
                "p50(ms)",
                "p95(ms)",
            ],
            rows,
        )
    )
    lines.append("")
    lines.append(
        "延迟口径：优先使用服务端 `duration_ms`，异常题使用本地墙钟时间；"
        "错误样本同样计入延迟统计。"
    )
    lines.append("")

    # 3. 分组指标
    lines.append("## 3. 按 query_type 分组对比")
    lines.append("")
    if complete_groups:
        query_types = sorted(
            {
                query_type
                for group in complete_groups
                for query_type in group["by_query_type"]
            }
        )
        for metric, title in (
            ("recall_at_1", "Recall@1"),
            ("recall_at_5", "Recall@5"),
            ("recall_at_10", "Recall@10"),
            ("mrr_at_10", "MRR@10"),
        ):
            lines.append(f"### {title}")
            lines.append("")
            rows = []
            for query_type in query_types:
                row = [query_type]
                for group in complete_groups:
                    value = group["by_query_type"].get(query_type, {}).get(metric)
                    row.append(pct(value) if metric != "mrr_at_10" else mrr(value))
                rows.append(row)
            lines.append(
                md_table(
                    ["query_type"] + [short_group_name(group["name"]) for group in complete_groups],
                    rows,
                )
            )
            lines.append("")
    else:
        lines.append("（没有完整完成的分组）")
        lines.append("")

    # 4. 重排审计
    lines.append("## 4. 大模型重排真实执行审计（第 4 组）")
    lines.append("")
    audit = next(
        (group.get("rerank_audit") for group in groups if group["name"] == GROUP_4),
        None,
    )
    if not audit:
        lines.append("（第 4 组未执行）")
        lines.append("")
    else:
        if audit.get("warning"):
            lines.append(f"**⚠️ 告警：{audit['warning']}**")
            lines.append("")
        lines.append(f"- 第 4 组有效题数：{audit['total']}；请求异常：{audit['request_errors']}")
        lines.append(f"- 带重排载荷的题目：{audit['with_rerank_payload']}；无载荷：{audit['no_rerank_payload']}")
        lines.append(f"- 模型调用尝试：{audit['model_call_attempted']}")
        lines.append(
            f"- **真实大模型重排成功**（`model_call_succeeded == true` 且 `fallback == false`）："
            f"**{audit['model_rerank_success']}**"
        )
        lines.append(f"- **fallback 降级**：**{audit['fallback']}**")
        lines.append(
            "- provider 分布："
            + "，".join(f"`{key}` {value}" for key, value in audit["provider_distribution"].items())
        )
        lines.append(
            "- model 分布："
            + "，".join(f"`{key}` {value}" for key, value in audit["model_distribution"].items())
        )
        lines.append("")
        if audit["error_distribution"]:
            lines.append("`rerank.error` 分布：")
            lines.append("")
            rows = [
                [f"`{md_cell(error, 80)}`", count]
                for error, count in sorted(
                    audit["error_distribution"].items(), key=lambda pair: pair[1], reverse=True
                )
            ]
            lines.append(md_table(["rerank.error", "次数"], rows))
            lines.append("")
        else:
            lines.append("`rerank.error` 分布：无错误。")
            lines.append("")

    # 5. 正负例
    lines.append("## 5. 典型正负例（第 3 组 → 第 4 组）")
    lines.append("")
    analysis = report["case_analysis"]
    if not analysis["available"]:
        lines.append("（第 3、4 组未同时完成，无法对比）")
        lines.append("")
    else:
        lines.append(
            f"- 重排改善案例（目标从 >3 名或榜外拉进 Top-3）：{analysis['positive_total']}"
        )
        lines.append(f"- 重排拉偏 Badcase：{analysis['badcase_total']}")
        lines.append("")

        lines.append("### 5.1 重排改善案例")
        lines.append("")
        if analysis["positives"]:
            rows = [
                [
                    md_cell(item["id"], 24),
                    md_cell(item["query"], 40),
                    item["query_type"],
                    "榜外" if item["rank_before"] == 0 else f"第 {item['rank_before']} 名",
                    f"第 {item['rank_after']} 名",
                    md_cell(", ".join(item["expected_product_ids"]), 30),
                ]
                for item in analysis["positives"][:10]
            ]
            lines.append(
                md_table(
                    ["id", "query", "query_type", "重排前", "重排后", "目标商品"],
                    rows,
                )
            )
        else:
            lines.append("（无）")
        lines.append("")

        lines.append("### 5.2 重排拉偏 Badcase")
        lines.append("")
        if analysis["badcases"]:
            rows = [
                [
                    md_cell(item["id"], 24),
                    md_cell(item["query"], 40),
                    item["query_type"],
                    f"第 {item['rank_before']} 名",
                    "榜外" if item["rank_after"] == 0 else f"第 {item['rank_after']} 名",
                    md_cell(", ".join(item["expected_product_ids"]), 30),
                ]
                for item in analysis["badcases"][:10]
            ]
            lines.append(
                md_table(
                    ["id", "query", "query_type", "重排前", "重排后", "目标商品"],
                    rows,
                )
            )
        else:
            lines.append("（无）")
        lines.append("")
        lines.append(
            "注：Markdown 只展示排序最靠前的前 10 条，完整列表见 `report.json` 的 "
            "`case_analysis`。"
        )
        lines.append("")

    lines.append("## 6. 说明")
    lines.append("")
    lines.append(
        "1. 四组实验顺序执行，每组开始前通过 `PATCH /api/v1/admin/configs/{key}` "
        "下发该组配置并回读校验。"
    )
    lines.append(
        "2. `retrieval.keyword.enabled` / `retrieval.vector.enabled` 为本次补齐的运行时开关，"
        "默认均为 `true`，默认配置下行为不变。"
    )
    lines.append(
        "3. 第 4 组请求体显式传 `rerank_model_enabled=true`，其余组传 `false`；"
        "所有组 `llm_filter_enabled=false`。"
    )
    lines.append(
        "4. 若第 4 组 `model_rerank_success == 0`，说明结果由规则重排或空召回产生，"
        "不能归因于大模型重排。"
    )
    lines.append(
        "5. 默认 `constraints` 为空（`brands/terms/categories` 均为空数组），四组仅以 "
        "query 参与检索；仅显式传 `--use-case-constraints` 时才使用数据集 metadata 真值约束。"
    )
    lines.append("6. 第 2 组纯向量召回保留 Milvus 相似度排序，不经过词法重排。")
    lines.append("")
    return "\n".join(lines)


def build_report(args, cases, invalid, raw, snapshot, restore_info, state, out_dir):
    groups_payload = []
    for group in state["groups"]:
        results = group["results"]
        payload = {
            "name": group["name"],
            "label": group["label"],
            "config": group["config"],
            "complete": group["complete"],
            "duration_ms": group.get("duration_ms", 0),
            "summary": summarize(results),
            "by_query_type": group_by_query_type(results),
            "results": results,
        }
        if group["name"] == GROUP_4:
            payload["rerank_audit"] = rerank_audit(results, args.rerank_model)
        groups_payload.append(payload)

    complete = [group for group in groups_payload if group["complete"]]
    deltas = []
    for previous, current in zip(complete, complete[1:]):
        deltas.append(
            {
                "from": previous["name"],
                "to": current["name"],
                "recall_at_10_delta": current["summary"]["recall_at_10"]
                - previous["summary"]["recall_at_10"],
                "mrr_at_10_delta": current["summary"]["mrr_at_10"]
                - previous["summary"]["mrr_at_10"],
                "avg_ms_delta": current["summary"]["avg_ms"] - previous["summary"]["avg_ms"],
            }
        )

    failure = state.get("failure")
    complete_all = failure is None and len(complete) == len(groups_payload)
    report = {
        "type": "product_rerank_ablation",
        "status": "completed" if complete_all else "failed",
        "failure": failure,
        "generated_at": datetime.now().astimezone().isoformat(timespec="seconds"),
        "base_url": args.base_url,
        "dataset": args.dataset,
        "dataset_raw_cases": raw,
        "dataset_invalid_cases": invalid,
        "total_cases": len(cases),
        "limit": args.limit,
        "mode": "全量" if args.limit <= 0 else f"smoke（前 {len(cases)} 题）",
        "top_k": args.top_k,
        "delay_ms": args.delay_ms,
        "rerank_model": args.rerank_model,
        "use_case_constraints": bool(args.use_case_constraints),
        "out_dir": str(out_dir),
        "config_snapshot": {
            key: {
                "key": key,
                "exists": snap["exists"],
                "value": snap["value"],
                "value_type": snap["value_type"],
                "masked": snap["masked"],
            }
            for key, snap in snapshot.items()
        },
        "config_restore": restore_info,
        "groups": groups_payload,
        "comparison": deltas,
        "case_analysis": build_case_analysis(groups_payload),
    }
    return report


def parse_args(argv):
    parser = argparse.ArgumentParser(
        description="商品检索与大模型重排 4 组消融量化评测（仅标准库）"
    )
    parser.add_argument(
        "--base-url", default="http://127.0.0.1:8080/api/v1", help="后端 API 根地址"
    )
    parser.add_argument(
        "--dataset",
        default="quality/data/eval/rag_recall_cases.jsonl",
        help="评测数据集 JSONL 路径",
    )
    parser.add_argument("--admin-user", default="admin", help="管理员账号")
    parser.add_argument("--admin-pass", default="admin123456", help="管理员密码")
    parser.add_argument(
        "--rerank-model", default="qwen3.7-text-rerank", help="第 4 组使用的大模型重排模型"
    )
    parser.add_argument("--top-k", type=int, default=10, help="每题返回条数 / 指标截断")
    parser.add_argument(
        "--delay-ms", type=int, default=150, help="单题请求间隔（毫秒），遇 429 自动退避"
    )
    parser.add_argument(
        "--limit",
        type=int,
        default=0,
        help="0 表示跑全量；正整数表示只跑前 N 题用于 smoke 验证",
    )
    parser.add_argument(
        "--out-dir",
        default=None,
        help="报告目录，默认 quality/reports/product_rerank_ablation_<timestamp>",
    )
    parser.add_argument(
        "--use-case-constraints",
        action="store_true",
        help="显式启用数据集 metadata 的 brand/sub_category/category 作为检索约束；"
        "默认关闭，避免真值约束泄露、保证纯 query 公平消融",
    )
    args = parser.parse_args(argv)
    if args.top_k <= 0:
        parser.error("--top-k 必须为正整数")
    if args.delay_ms < 0:
        parser.error("--delay-ms 不能为负数")
    if args.limit < 0:
        parser.error("--limit 不能为负数")
    return args


def run_groups(session, cases, args, state):
    for name, label, config in build_groups(args.rerank_model):
        print(f"\n[组 {name}] 下发配置并回读校验…", file=sys.stderr)
        session.apply_group_config({"name": name, "label": label, "config": config})
        group_state = {
            "name": name,
            "label": label,
            "config": config,
            "results": [],
            "complete": False,
            "started_at": time.time(),
        }
        state["groups"].append(group_state)
        consecutive_transport_errors = 0

        for index, case in enumerate(cases, 1):
            result = session.run_case(case, name, args.top_k, args.use_case_constraints)
            group_state["results"].append(result)
            if result["status"] == "error" and result.get("transport_error"):
                consecutive_transport_errors += 1
                if consecutive_transport_errors >= MAX_CONSECUTIVE_TRANSPORT_ERRORS:
                    raise RuntimeError(
                        f"连续 {consecutive_transport_errors} 次网络层请求失败，"
                        "服务可能已不可用；已中止评测以避免无效空转。"
                    )
            else:
                consecutive_transport_errors = 0

            if index % 25 == 0 or index == len(cases):
                summary = summarize(group_state["results"])
                print(
                    f"  {index}/{len(cases)} 错误 {summary['errors']} "
                    f"R@10 {pct(summary['recall_at_10'])} MRR {mrr(summary['mrr_at_10'])}",
                    file=sys.stderr,
                )
            if args.delay_ms and index < len(cases):
                time.sleep(args.delay_ms / 1000.0)

        group_state["duration_ms"] = int((time.time() - group_state["started_at"]) * 1000)
        group_state["complete"] = True


def main(argv=None):
    args = parse_args(argv)
    dataset = Path(args.dataset)
    if not dataset.is_file():
        print(f"数据集不存在：{args.dataset}", file=sys.stderr)
        return 2
    try:
        cases, invalid, raw = load_cases(args.dataset, args.limit)
    except (OSError, json.JSONDecodeError) as exc:
        print(f"读取数据集失败：{exc}", file=sys.stderr)
        return 2
    if invalid:
        print(f"跳过 {invalid} 行无效用例（缺少 query 或 expected_product_ids）", file=sys.stderr)
    if not cases:
        print("没有可执行的有效用例", file=sys.stderr)
        return 2

    timestamp = time.strftime("%Y%m%d_%H%M%S")
    out_dir = (
        Path(args.out_dir)
        if args.out_dir
        else Path("quality/reports") / f"product_rerank_ablation_{timestamp}"
    )

    session = ApiSession(args.base_url, args.delay_ms)
    try:
        session.login(args.admin_user, args.admin_pass)
    except Exception as exc:  # noqa: BLE001
        print(f"管理员登录失败：{exc}", file=sys.stderr)
        return 2

    try:
        snapshot = session.snapshot_configs()
    except Exception as exc:  # noqa: BLE001
        print(f"读取配置快照失败，未做任何修改：{exc}", file=sys.stderr)
        return 2

    state = {"groups": [], "failure": None}
    try:
        print(
            f"开始消融评测：{len(cases)} 题 × 4 组，Top-K={args.top_k}，"
            f"重排模型={args.rerank_model}",
            file=sys.stderr,
        )
        run_groups(session, cases, args, state)
    except BaseException as exc:  # noqa: BLE001 - 包括 KeyboardInterrupt
        state["failure"] = f"{type(exc).__name__}: {exc}" if str(exc) else type(exc).__name__
        print(f"\n评测中断：{state['failure']}", file=sys.stderr)
    finally:
        print("\n正在恢复原始配置…", file=sys.stderr)
        try:
            restore_info = session.restore_config(snapshot)
        except BaseException as exc:  # noqa: BLE001 - 恢复失败也要写报告
            restore_info = {
                "attempted": True,
                "targets": {},
                "masked_keys": [],
                "errors": [{"key": "*", "error": f"{type(exc).__name__}: {exc}"}],
                "verified": False,
                "mismatches": [],
            }
        if restore_info.get("verified"):
            print("配置已恢复并校验通过。", file=sys.stderr)
        else:
            print(
                "配置恢复未通过校验，请手动检查！"
                f" mismatches={restore_info.get('mismatches')}",
                file=sys.stderr,
            )

    report = build_report(
        args, cases, invalid, raw, snapshot, restore_info, state, out_dir
    )
    out_dir.mkdir(parents=True, exist_ok=True)
    json_path = out_dir / "report.json"
    md_path = out_dir / "report.md"
    with open(json_path, "w", encoding="utf-8") as handle:
        json.dump(report, handle, ensure_ascii=False, indent=2)
    with open(md_path, "w", encoding="utf-8") as handle:
        handle.write(build_markdown(report))

    print("\n========== 汇总 ==========")
    for group in report["groups"]:
        if not group["complete"]:
            continue
        summary = group["summary"]
        print(
            f"{group['name']}: 题数 {summary['total']} 错误 {summary['errors']} "
            f"R@1 {pct(summary['recall_at_1'])} R@5 {pct(summary['recall_at_5'])} "
            f"R@10 {pct(summary['recall_at_10'])} MRR {mrr(summary['mrr_at_10'])} "
            f"avg {ms(summary['avg_ms'])}ms"
        )
    print(f"\nreport.json: {json_path}")
    print(f"report.md:   {md_path}")
    if report["status"] != "completed":
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
