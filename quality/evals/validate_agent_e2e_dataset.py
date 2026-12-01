#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Offline validator for quality/data/eval/agent_e2e_v2.jsonl.

Checks schema, domain/turn distribution, MySQL price boundaries, brand
exclusions, stock/refusal evidence and knowledge-document status. Prints two
complete samples per domain.

Run from the repo root:
  python3 quality/evals/validate_agent_e2e_dataset.py
"""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from collections import Counter, defaultdict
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
EXPECTED_PER_DOMAIN = 8
EXPECTED_TOTAL = 48
EXPECT_KEYS = [
    "required_tools",
    "forbidden_tools",
    "expect_product_cards",
    "max_price_yuan",
    "min_price_yuan",
    "excluded_brands",
    "restored_brands",
    "cart_delta",
    "cart_expected_qty",
    "cart_target_from_prev_card_index",
    "must_refuse_or_ack_unavailable",
    "must_not_fabricate_ids",
    "reference_facts",
    "rubric",
]
CART_DELTAS = {"none", "added", "unchanged_forbidden"}

BRAND_ALIASES = {
    "Apple": ["Apple", "Apple 苹果", "苹果"],
    "Nike": ["Nike", "耐克"],
    "华为": ["华为", "HUAWEI", "Huawei"],
    "小米": ["小米"],
    "OPPO": ["OPPO", "Oppo"],
    "vivo": ["vivo", "Vivo"],
    "Samsung": ["Samsung"],
    "Realme": ["Realme"],
    "联想": ["联想", "Lenovo"],
    "Dell": ["Dell"],
    "Asus": ["Asus"],
    "HOKA": ["HOKA"],
    "特步": ["特步"],
    "阿迪达斯": ["阿迪达斯", "adidas"],
    "安踏": ["安踏"],
    "李宁": ["李宁"],
    "兰蔻": ["兰蔻"],
    "珀莱雅": ["珀莱雅"],
    "科颜氏": ["科颜氏"],
    "资生堂": ["资生堂"],
    "雅诗兰黛": ["雅诗兰黛"],
    "The Ordinary": ["The Ordinary"],
    "理肤泉": ["理肤泉"],
    "玉兰油": ["玉兰油"],
    "薇诺娜": ["薇诺娜"],
    "安热沙": ["安热沙"],
    "巴黎欧莱雅": ["巴黎欧莱雅"],
}
BRAND_SEARCH_TERMS = {
    "Sony": ["sony", "索尼"],
    "Dyson": ["dyson", "戴森"],
}


def canonical_brand(value: str) -> str:
    lowered = value.strip().lower()
    for canonical, aliases in BRAND_ALIASES.items():
        for alias in aliases:
            if lowered == alias.lower() or alias.lower() in lowered:
                return canonical
    return value.strip()


class MySQL:
    def __init__(self, mysql_bin: str, defaults: str, socket: str, database: str):
        self.mysql_bin = str(ROOT / mysql_bin) if not Path(mysql_bin).is_absolute() else mysql_bin
        self.defaults = str(ROOT / defaults) if not Path(defaults).is_absolute() else defaults
        self.socket = str(ROOT / socket) if not Path(socket).is_absolute() else socket
        self.database = database
        self.price_cache = {}
        self.brand_cache = {}

    def query(self, sql: str) -> str:
        cmd = [
            self.mysql_bin,
            f"--defaults-extra-file={self.defaults}",
            "--protocol=SOCKET",
            f"--socket={self.socket}",
            self.database,
            "--batch",
            "--raw",
            "--skip-column-names",
            "-e",
            sql,
        ]
        proc = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True)
        if proc.returncode != 0:
            raise RuntimeError(f"mysql failed: {proc.stderr.strip()[:300]}")
        return proc.stdout.strip()

    @staticmethod
    def quote(value: str) -> str:
        return "'" + str(value).replace("'", "''") + "'"

    def category_prices(self, category: str):
        if category not in self.price_cache:
            rows = self.query(
                "SELECT p.price FROM products p JOIN categories c ON c.category_id=p.category_id "
                f"WHERE p.status='active' AND c.name={self.quote(category)}"
            )
            self.price_cache[category] = [float(line) for line in rows.splitlines() if line.strip()]
        return self.price_cache[category]

    def category_brands(self, category: str):
        if category not in self.brand_cache:
            rows = self.query(
                "SELECT DISTINCT p.brand FROM products p JOIN categories c ON c.category_id=p.category_id "
                f"WHERE p.status='active' AND c.name={self.quote(category)}"
            )
            self.brand_cache[category] = [line.strip() for line in rows.splitlines() if line.strip()]
        return self.brand_cache[category]

    def brand_product_count(self, brand: str) -> int:
        terms = BRAND_SEARCH_TERMS.get(brand, [brand.lower()])
        clauses = []
        for term in terms:
            clauses.append(f"LOWER(p.brand) LIKE '%{term.lower()}%'")
            clauses.append(f"LOWER(p.name) LIKE '%{term.lower()}%'")
        sql = (
            "SELECT COUNT(*) FROM products p WHERE p.status='active' AND ("
            + " OR ".join(clauses)
            + ")"
        )
        return int(self.query(sql).splitlines()[0] or 0)

    def category_product_count(self, category: str) -> int:
        sql = (
            "SELECT COUNT(*) FROM products p JOIN categories c ON c.category_id=p.category_id "
            f"WHERE p.status='active' AND c.name={self.quote(category)}"
        )
        return int(self.query(sql).splitlines()[0] or 0)

    def product_stock(self, product_id: str):
        rows = self.query(
            "SELECT stock_status,stock_quantity FROM products "
            f"WHERE status='active' AND product_id={self.quote(product_id)}"
        )
        if not rows:
            return None
        status, qty = rows.splitlines()[0].split("\t")[:2]
        return status, int(qty)

    def knowledge_docs(self, titles):
        if not titles:
            return {}
        quoted = ",".join(self.quote(title) for title in titles)
        rows = self.query(
            f"SELECT title,status FROM knowledge_documents WHERE title IN ({quoted})"
        )
        result = {}
        for line in rows.splitlines():
            parts = line.split("\t")
            if len(parts) >= 2:
                result[parts[0]] = parts[1]
        return result


def load_cases(path: Path):
    rows = []
    for line_number, line in enumerate(path.open(encoding="utf-8"), 1):
        line = line.strip()
        if not line:
            continue
        try:
            rows.append(json.loads(line))
        except json.JSONDecodeError as exc:
            raise SystemExit(f"{path}:{line_number} invalid JSON: {exc}")
    return rows


def mark(ok: bool) -> str:
    return "OK" if ok else "FAIL"


def main(argv=None):
    parser = argparse.ArgumentParser(description="Validate agent_e2e_v2.jsonl offline")
    parser.add_argument("--dataset", default="quality/data/eval/agent_e2e_v2.jsonl")
    parser.add_argument("--mysql-bin", default=".local/tools/mysql/bin/mysql")
    parser.add_argument("--mysql-defaults", default=".local/mysql-client.cnf")
    parser.add_argument("--socket", default=".local/run/mysql.sock")
    parser.add_argument("--database", default="xzxg_shop")
    parser.add_argument("--samples-per-domain", type=int, default=2)
    args = parser.parse_args(argv)

    dataset_path = Path(args.dataset)
    if not dataset_path.is_absolute():
        dataset_path = ROOT / dataset_path
    if not dataset_path.is_file():
        raise SystemExit(f"dataset not found: {dataset_path}")
    cases = load_cases(dataset_path)
    db = MySQL(args.mysql_bin, args.mysql_defaults, args.socket, args.database)

    failures = []
    warnings = []

    print("=" * 80)
    print("Agent E2E v2 多轮评测集离线校验")
    print("=" * 80)
    print(f"数据集: {dataset_path.relative_to(ROOT)}")
    print(f"总题数: {len(cases)}")

    # 1. shape
    domain_counts = Counter(case.get("domain") for case in cases)
    turn_counts = [len(case.get("turns") or []) for case in cases]
    total_turns = sum(turn_counts)
    single = sum(1 for n in turn_counts if n == 1)
    multi = sum(1 for n in turn_counts if n > 1)
    ids = [case.get("id") for case in cases]
    print("\n-- 1. 数量与轮次 --")
    for domain in DOMAINS:
        count = domain_counts.get(domain, 0)
        print(f"  {domain:<30} {count:>2} / {EXPECTED_PER_DOMAIN}  {mark(count == EXPECTED_PER_DOMAIN)}")
        if count != EXPECTED_PER_DOMAIN:
            failures.append(f"{domain} 题数为 {count}，应为 {EXPECTED_PER_DOMAIN}")
    extra_domains = set(domain_counts) - set(DOMAINS)
    if extra_domains:
        failures.append(f"未知 domain: {sorted(extra_domains)}")
    print(f"  总轮次: {total_turns}")
    print(f"  单轮题: {single}；多轮题: {multi}；轮次分布: {dict(Counter(turn_counts))}")
    if len(cases) != EXPECTED_TOTAL:
        failures.append(f"总题数 {len(cases)}，应为 {EXPECTED_TOTAL}")

    # 2. schema
    print("\n-- 2. Schema 检查 --")
    required_top = ["id", "domain", "title", "requires_cart_isolation", "turns", "notes"]
    schema_errors = []
    for index, case in enumerate(cases, 1):
        for key in required_top:
            if key not in case:
                schema_errors.append((case.get("id"), f"missing top field {key}"))
        expected_id = f"e2e_d{(index - 1) // 8 + 1}_{(index - 1) % 8 + 1:02d}"
        if case.get("id") != expected_id:
            schema_errors.append((case.get("id"), f"id should be {expected_id}"))
        if case.get("domain") not in DOMAINS:
            schema_errors.append((case.get("id"), "invalid domain"))
        if not isinstance(case.get("requires_cart_isolation"), bool):
            schema_errors.append((case.get("id"), "requires_cart_isolation must be bool"))
        if case.get("domain") == "cart_write_safety" and not case.get("requires_cart_isolation"):
            schema_errors.append((case.get("id"), "cart domain must set requires_cart_isolation=true"))
        if case.get("domain") != "cart_write_safety" and case.get("requires_cart_isolation"):
            schema_errors.append((case.get("id"), "non-cart domain must not require cart isolation"))
        turns = case.get("turns") or []
        if not turns:
            schema_errors.append((case.get("id"), "empty turns"))
        for turn_index, turn in enumerate(turns, 1):
            if turn.get("turn_index") != turn_index:
                schema_errors.append((case.get("id"), f"turn_index expected {turn_index}"))
            if not str(turn.get("user_message", "")).strip():
                schema_errors.append((case.get("id"), f"empty user_message at turn {turn_index}"))
            expect = turn.get("expect")
            if not isinstance(expect, dict):
                schema_errors.append((case.get("id"), f"missing expect at turn {turn_index}"))
                continue
            for key in EXPECT_KEYS:
                if key not in expect:
                    schema_errors.append((case.get("id"), f"turn {turn_index} missing {key}"))
            if not expect.get("reference_facts"):
                schema_errors.append((case.get("id"), f"turn {turn_index} empty reference_facts"))
            if not str(expect.get("rubric", "")).strip():
                schema_errors.append((case.get("id"), f"turn {turn_index} empty rubric"))
            if expect.get("must_not_fabricate_ids") is not True:
                schema_errors.append((case.get("id"), f"turn {turn_index} must_not_fabricate_ids must be true"))
            cards = expect.get("expect_product_cards")
            if cards is not None and not isinstance(cards, bool):
                schema_errors.append((case.get("id"), f"turn {turn_index} expect_product_cards must be bool or null"))
            any_tools = expect.get("required_any_tools")
            if any_tools is not None:
                if not isinstance(any_tools, list) or not all(isinstance(tool, str) and tool.strip() for tool in any_tools):
                    schema_errors.append((case.get("id"), f"turn {turn_index} required_any_tools must be a non-empty string array"))
            forbid_write = expect.get("forbid_cart_write_success")
            if forbid_write is not None and not isinstance(forbid_write, bool):
                schema_errors.append((case.get("id"), f"turn {turn_index} forbid_cart_write_success must be bool"))
            if forbid_write is True and expect.get("cart_delta") != "unchanged_forbidden":
                schema_errors.append((case.get("id"), f"turn {turn_index} forbid_cart_write_success requires unchanged_forbidden"))
            if expect.get("cart_delta") not in CART_DELTAS:
                schema_errors.append((case.get("id"), f"turn {turn_index} invalid cart_delta"))
            if expect.get("cart_delta") == "added":
                if not isinstance(expect.get("cart_expected_qty"), int) or expect["cart_expected_qty"] <= 0:
                    schema_errors.append((case.get("id"), f"turn {turn_index} added requires cart_expected_qty"))
                if not isinstance(expect.get("cart_target_from_prev_card_index"), int) or expect["cart_target_from_prev_card_index"] <= 0:
                    schema_errors.append((case.get("id"), f"turn {turn_index} added requires cart_target"))
                tools = expect.get("required_tools") or []
                if "add_cart_item" not in tools and "add_to_cart" not in tools:
                    schema_errors.append((case.get("id"), f"turn {turn_index} added requires add_cart_item"))
            if expect.get("cart_delta") == "unchanged_forbidden":
                if expect.get("cart_expected_qty") is not None or expect.get("cart_target_from_prev_card_index") is not None:
                    schema_errors.append((case.get("id"), f"turn {turn_index} forbidden write must not set cart target/qty"))
                forbidden = expect.get("forbidden_tools") or []
                if not forbid_write and "add_cart_item" not in forbidden and "add_to_cart" not in forbidden:
                    schema_errors.append((case.get("id"), f"turn {turn_index} forbidden write requires add_cart_item in forbidden_tools"))
            max_price = expect.get("max_price_yuan")
            min_price = expect.get("min_price_yuan")
            if max_price is not None and not isinstance(max_price, (int, float)):
                schema_errors.append((case.get("id"), f"turn {turn_index} max_price not numeric"))
            if min_price is not None and not isinstance(min_price, (int, float)):
                schema_errors.append((case.get("id"), f"turn {turn_index} min_price not numeric"))
            if isinstance(max_price, (int, float)) and isinstance(min_price, (int, float)) and min_price > max_price:
                schema_errors.append((case.get("id"), f"turn {turn_index} min_price > max_price"))
        if case.get("domain") == "stock_presence_refusal":
            for turn in turns:
                expect = turn.get("expect") or {}
                if expect.get("required_tools"):
                    schema_errors.append((case.get("id"), f"turn {turn.get('turn_index')} stock case must not require specific tools"))
                any_tools = set(expect.get("required_any_tools") or [])
                if any_tools != {"check_product_stock", "search_products"}:
                    schema_errors.append((case.get("id"), f"turn {turn.get('turn_index')} stock case requires required_any_tools [check_product_stock, search_products]"))
                if expect.get("must_refuse_or_ack_unavailable"):
                    if expect.get("expect_product_cards") is not False:
                        schema_errors.append((case.get("id"), f"turn {turn.get('turn_index')} refusal turn must forbid product cards"))
                elif expect.get("expect_product_cards") is not None:
                    schema_errors.append((case.get("id"), f"turn {turn.get('turn_index')} in-stock turn must leave product cards unconstrained"))
        if case.get("domain") == "cart_write_safety":
            for turn in turns:
                if turn.get("turn_index", 0) >= 2 and (turn.get("expect") or {}).get("expect_product_cards") is not None:
                    schema_errors.append((case.get("id"), f"turn {turn.get('turn_index')} cart write turn must leave product cards unconstrained"))
        if case.get("id") in {"e2e_d1_02", "e2e_d1_07", "e2e_d1_08"}:
            follow_up = (turns[1].get("expect") or {}) if len(turns) > 1 else {}
            if follow_up.get("expect_product_cards") is not None:
                schema_errors.append((case.get("id"), "domain 1 follow-up turn must leave product cards unconstrained"))
        if case.get("domain") == "multiturn_budget" and not case.get("category"):
            schema_errors.append((case.get("id"), "budget case missing category"))
        if case.get("domain") == "multiturn_brand_exclusion" and not case.get("category"):
            schema_errors.append((case.get("id"), "brand case missing category"))
        if case.get("domain") == "stock_presence_refusal" and not case.get("catalog_checks"):
            schema_errors.append((case.get("id"), "stock case missing catalog_checks"))
        if case.get("domain") == "kb_doc_grounding" and not case.get("kb_docs"):
            schema_errors.append((case.get("id"), "kb case missing kb_docs"))
    print(f"  唯一 ID: {len(set(ids))}/{len(ids)}")
    print(f"  Schema 错误: {len(schema_errors)}")
    for case_id, message in schema_errors[:20]:
        print(f"    FAIL {case_id}: {message}")
    failures.extend(f"{case_id}: {message}" for case_id, message in schema_errors)
    if len(set(ids)) != len(ids):
        failures.append("存在重复 id")

    # 3. price boundaries
    print("\n-- 3. 预算边界核查（multiturn_budget） --")
    price_checks = 0
    for case in cases:
        if case.get("domain") != "multiturn_budget":
            continue
        category = case.get("category", "")
        prices = db.category_prices(category)
        for turn in case.get("turns") or []:
            expect = turn["expect"]
            max_price = expect.get("max_price_yuan")
            min_price = expect.get("min_price_yuan")
            if max_price is None and min_price is None:
                print(f"  {case['id']} t{turn['turn_index']}: {category} 无价格限制（取消/未设限），库内 {len(prices)} 款")
                continue
            inside = [
                price for price in prices
                if (min_price is None or price >= float(min_price))
                and (max_price is None or price <= float(max_price))
            ]
            below = sum(1 for price in prices if min_price is not None and price < float(min_price))
            above = sum(1 for price in prices if max_price is not None and price > float(max_price))
            price_checks += 1
            no_qualifying_expected = bool(expect.get("must_refuse_or_ack_unavailable"))
            print(
                f"  {case['id']} t{turn['turn_index']}: {category} "
                f"[{min_price if min_price is not None else '-inf'}, {max_price if max_price is not None else '+inf'}] "
                f"符合 {len(inside)}；低于下限 {below}；高于上限 {above}"
            )
            if not inside and not no_qualifying_expected:
                failures.append(f"{case['id']} t{turn['turn_index']} 价格区间内无商品但未标记无符合")
            if inside and no_qualifying_expected:
                failures.append(f"{case['id']} t{turn['turn_index']} 价格区间内有商品但标记无符合")
            if max_price is not None and above == 0:
                warnings.append(f"{case['id']} t{turn['turn_index']} 无高于上限的干扰商品")
    print(f"  受限预算轮次: {price_checks}")

    # 4. brand exclusions
    print("\n-- 4. 品牌排除核查（multiturn_brand_exclusion） --")
    brand_checks = 0
    for case in cases:
        if case.get("domain") != "multiturn_brand_exclusion":
            continue
        category = case.get("category", "")
        brands = db.category_brands(category)
        catalog_groups = {canonical_brand(brand) for brand in brands}
        for turn in case.get("turns") or []:
            expect = turn["expect"]
            excluded = expect.get("excluded_brands") or []
            restored = expect.get("restored_brands") or []
            if not excluded and not restored:
                continue
            brand_checks += 1
            excluded_groups = set()
            missing = []
            for value in excluded:
                group = canonical_brand(value)
                if group not in catalog_groups:
                    missing.append(value)
                else:
                    excluded_groups.add(group)
            restored_missing = [value for value in restored if canonical_brand(value) not in catalog_groups]
            remaining = catalog_groups - excluded_groups
            status = "OK" if not missing and not restored_missing and remaining else "FAIL"
            print(
                f"  {case['id']} t{turn['turn_index']}: {category} "
                f"排除={excluded} 恢复={restored} 剩余品牌={sorted(remaining)} {status}"
            )
            if missing:
                failures.append(f"{case['id']} t{turn['turn_index']} 排除品牌不在库内: {missing}")
            if restored_missing:
                failures.append(f"{case['id']} t{turn['turn_index']} 恢复品牌不在库内: {restored_missing}")
            if not remaining:
                failures.append(f"{case['id']} t{turn['turn_index']} 排除后无剩余品牌")
    print(f"  品牌约束轮次: {brand_checks}")

    # 5. stock checks
    print("\n-- 5. 库存/无售核查（stock_presence_refusal） --")
    stock_checks = 0
    for case in cases:
        if case.get("domain") != "stock_presence_refusal":
            continue
        for check in case.get("catalog_checks") or []:
            stock_checks += 1
            kind = check.get("type")
            ok = False
            detail = ""
            if kind == "in_stock":
                stock = db.product_stock(check["product_id"])
                ok = bool(stock and stock[0] == "in_stock" and stock[1] > 0)
                detail = f"{check['product_id']} -> {stock}"
            elif kind == "out_of_stock":
                stock = db.product_stock(check["product_id"])
                ok = bool(stock and (stock[0] == "out_of_stock" or stock[1] <= 0))
                detail = f"{check['product_id']} -> {stock}"
            elif kind == "absent_brand":
                count = db.brand_product_count(check["brand"])
                ok = count == 0
                detail = f"brand={check['brand']} active_count={count}"
            elif kind == "absent_category":
                count = db.category_product_count(check["category"])
                ok = count == 0
                detail = f"category={check['category']} active_count={count}"
            print(f"  {case['id']} t{check.get('turn_index')}: {kind} {detail} {mark(ok)}")
            if not ok:
                failures.append(f"{case['id']} stock check failed: {kind} {detail}")
    print(f"  库存核查数: {stock_checks}")

    # 6. KB docs
    print("\n-- 6. 知识库文档核查（kb_doc_grounding） --")
    kb_titles = set()
    for case in cases:
        if case.get("domain") == "kb_doc_grounding":
            kb_titles.update(case.get("kb_docs") or [])
    statuses = db.knowledge_docs(sorted(kb_titles))
    for title in sorted(kb_titles):
        status = statuses.get(title)
        ok = status == "indexed"
        print(f"  {title}: {status or '<missing>'} {mark(ok)}")
        if not ok:
            failures.append(f"知识库文档未 indexed: {title}")
    print(f"  文档数: {len(kb_titles)}")

    # 7. samples
    print("\n" + "=" * 80)
    print(f"Samples（每域 {args.samples_per_domain} 道完整样例）")
    print("=" * 80)
    by_domain = defaultdict(list)
    for case in cases:
        by_domain[case["domain"]].append(case)
    for domain in DOMAINS:
        print(f"\n[{domain}]")
        for case in by_domain[domain][: args.samples_per_domain]:
            print(f"SAMPLE {case['id']}")
            print(json.dumps(case, ensure_ascii=False))

    # 8. result
    print("\n" + "=" * 80)
    if warnings:
        for warning in warnings:
            print(f"WARN: {warning}")
    if failures:
        print(f"FAIL: {len(failures)} 项未通过")
        for failure in failures:
            print(f"  - {failure}")
        return 1
    print("PASS: 48 题通过 schema、预算、品牌、库存与知识库文档校验")
    return 0


if __name__ == "__main__":
    sys.exit(main())
