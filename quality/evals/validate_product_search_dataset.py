#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Offline quality audit for quality/data/eval/product_search_hard_v2.jsonl.

Stdlib only. Validates structure, truth completeness against the 301 active
catalog export, brand leakage, query lengths and prints deterministic samples.

Usage:
  python3 quality/evals/validate_product_search_dataset.py
  python3 quality/evals/validate_product_search_dataset.py \
      --dataset quality/data/eval/product_search_hard_v2.jsonl \
      --catalog /tmp/sgagent_active_catalog.json
"""

from __future__ import annotations

import argparse
import json
import random
import re
import statistics
import sys
from collections import Counter, defaultdict
from pathlib import Path

EXPECTED_TYPES = (
    "no_brand_scenario",
    "colloquial_alias",
    "fine_grained_disambiguation",
    "long_tail_catalog",
    "negative_and_constraint",
)
EXPECTED_PER_TYPE = 24
EXPECTED_TOTAL = 120
MIN_LEN, MAX_LEN = 8, 32
BRAND_RATIO_LIMIT = 0.45

# 仅用于补充中文别名/英文品牌词的泄漏检查；主判断仍以目录 brand 字段为准。
COMMON_BRAND_WORDS = [
    "Apple", "苹果", "iPhone", "iPad", "MacBook", "HUAWEI", "华为", "小米",
    "OPPO", "vivo", "Nike", "耐克", "adidas", "阿迪达斯", "优衣库", "李宁",
    "安踏", "特步", "HOKA", "萨洛蒙", "迈乐", "始祖鸟", "北面", "The North Face",
    "Osprey", "SK-II", "兰蔻", "雅诗兰黛", "资生堂", "科颜氏", "珀莱雅",
    "玉兰油", "理肤泉", "薇诺娜", "安热沙", "巴黎欧莱雅", "花西子", "方里",
    "完美日记", "芳珂", "AHC", "珊珂", "露露乐蒙", "Lululemon", "三顿半",
    "雀巢", "红牛", "东鹏", "元气森林", "可口可乐", "蒙牛", "伊利",
    "农夫山泉", "东方树叶", "康师傅", "统一", "日清", "三只松鼠", "百草味",
    "良品铺子", "李锦记", "海天", "迪卡侬", "Calvin Klein", "Dior", "Chanel",
    "Gucci", "Rolex", "Prada", "Olay", "Vaseline",
]

BRAND_ALIASES = {
    "The North Face": ["北面"],
    "Nike": ["耐克"],
    "Apple 苹果": ["苹果"],
    "Calvin Klein": ["CK"],
    "New Balance": ["新百伦"],
    "Lululemon": ["露露乐蒙"],
}

# 这些词在目录里被当作 brand，但作为通用英文词会制造大量误报。
GENERIC_BRAND_TOKENS = {
    "the", "and", "co", "co.", "series", "collection", "fashion", "classic",
    "ice", "soft", "water", "glass", "carbon", "bamboo", "family", "house",
    "plant", "table", "silver", "kitchen", "cooking", "hand", "electric",
    "fine", "yellow", "green", "red", "metal", "iron", "wooden", "feather",
    "baseball", "basketball", "tennis", "football", "golf", "cricket",
    "volleyball", "american", "boxed", "chopping", "citrus", "egg", "fork",
    "grater", "knife", "lunch", "microwave", "mug", "pan", "plate", "slotted",
    "spice", "spoon", "tray", "beef", "chicken", "fish", "honey", "juice",
    "kiwi", "lemon", "milk", "mulberry", "potatoes", "protein", "rice",
    "strawberry", "tissue", "water", "decoration", "bath", "trends", "chic",
    "family", "attitude", "comfort", "elegance", "expression", "diva",
    "fashionista", "fun", "gold", "timepieces", "cat", "dog", "dior", "ice",
}


def brand_tokens(brand: str):
    tokens = set()
    for raw in re.split(r"[\s/&,，、]+", brand or ""):
        token = raw.strip()
        if not token:
            continue
        if token.lower() in GENERIC_BRAND_TOKENS:
            continue
        if len(token) < 2:
            continue
        tokens.add(token)
    for alias in BRAND_ALIASES.get(brand, []):
        tokens.add(alias)
    return tokens


def contains_brand(query: str, brand: str) -> bool:
    lowered = query.lower()
    return any(token.lower() in lowered for token in brand_tokens(brand))


def find_common_brand_words(query: str):
    lowered = query.lower()
    hits = []
    for word in COMMON_BRAND_WORDS:
        if word.lower() in lowered:
            hits.append(word)
    return hits


def load_jsonl(path: Path):
    rows = []
    with path.open(encoding="utf-8") as handle:
        for line_number, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise SystemExit(f"{path}:{line_number} 不是合法 JSON: {exc}")
    return rows


def pct(value: float) -> str:
    return f"{value * 100:.2f}%"


def main(argv=None):
    parser = argparse.ArgumentParser(description="商品检索难例集离线质量审计")
    parser.add_argument(
        "--dataset", default="quality/data/eval/product_search_hard_v2.jsonl"
    )
    parser.add_argument("--catalog", default="/tmp/sgagent_active_catalog.json")
    parser.add_argument("--samples-per-type", type=int, default=3)
    parser.add_argument("--seed", type=int, default=20261130)
    args = parser.parse_args(argv)

    dataset_path = Path(args.dataset)
    catalog_path = Path(args.catalog)
    if not dataset_path.is_file():
        raise SystemExit(f"数据集不存在: {dataset_path}")
    if not catalog_path.is_file():
        raise SystemExit(
            f"catalog 不存在: {catalog_path}；请先导出 301 个 active 商品到该路径"
        )

    catalog_rows = json.loads(catalog_path.read_text(encoding="utf-8"))
    catalog = {row["product_id"]: row for row in catalog_rows}
    rows = load_jsonl(dataset_path)

    failures = []
    warnings = []

    print("=" * 78)
    print("商品检索难例集离线质量审计")
    print("=" * 78)
    print(f"数据集      : {dataset_path}")
    print(f"目录快照    : {catalog_path}（{len(catalog)} 个 active 商品）")
    print(f"总行数      : {len(rows)}")
    if len(catalog) != 301:
        warnings.append(f"目录快照不是 301 个 active 商品，而是 {len(catalog)} 个")
    if len(rows) != EXPECTED_TOTAL:
        failures.append(f"总行数应为 {EXPECTED_TOTAL}，实际 {len(rows)}")

    # 1. 结构与分布
    type_counts = Counter()
    missing_fields = []
    bad_topk = []
    bad_expected_size = []
    bad_ids = []
    lengths = []
    multi_truth = 0
    categories = set()
    brands = set()
    query_seen = {}
    duplicate_queries = []
    duplicate_expected = []
    metadata_mismatch = []
    category_mismatch = []
    repeated_brand = []
    standalone_the = []

    for row in rows:
        for field in ("id", "query", "query_type", "top_k", "category",
                      "expected_product_ids", "rationale", "metadata"):
            if field not in row:
                missing_fields.append((row.get("id"), field))
        query = row.get("query", "")
        query_type = row.get("query_type", "")
        type_counts[query_type] += 1
        lengths.append(len(query))
        categories.add(row.get("category", ""))
        brands.add((row.get("metadata") or {}).get("brand", ""))
        if row.get("top_k") != 10:
            bad_topk.append(row.get("id"))
        expected = row.get("expected_product_ids") or []
        if not isinstance(expected, list) or not (1 <= len(expected) <= 4):
            bad_expected_size.append((row.get("id"), expected))
        if len(expected) > 1:
            multi_truth += 1
        if query in query_seen:
            duplicate_queries.append((query, query_seen[query], row.get("id")))
        else:
            query_seen[query] = row.get("id")
        if len(set(expected)) != len(expected):
            duplicate_expected.append((row.get("id"), expected))
        metadata = row.get("metadata") or {}
        main_id = metadata.get("product_id")
        if expected and main_id != expected[0]:
            metadata_mismatch.append((row.get("id"), main_id, expected[0]))
        if main_id in catalog:
            if metadata.get("brand") != catalog[main_id]["brand"]:
                metadata_mismatch.append((row.get("id"), "brand", metadata.get("brand")))
            if metadata.get("title") != catalog[main_id]["name"]:
                metadata_mismatch.append((row.get("id"), "title", metadata.get("title")))
            if row.get("category") != catalog[main_id]["category_name"]:
                category_mismatch.append((row.get("id"), row.get("category"), catalog[main_id]["category_name"]))
        for token in brand_tokens(metadata.get("brand", "")):
            if len(token) >= 2 and query.lower().count(token.lower()) >= 2:
                repeated_brand.append((row.get("id"), query, token))
        if re.search(r"(?<![A-Za-z])The(?![A-Za-z])", query, re.IGNORECASE):
            standalone_the.append((row.get("id"), query))
        if not re.fullmatch(r"hard_\d{3}", row.get("id", "")):
            bad_ids.append(row.get("id"))

    print("\n-- 1. 数量与分布 --")
    for query_type in EXPECTED_TYPES:
        count = type_counts.get(query_type, 0)
        mark = "OK" if count == EXPECTED_PER_TYPE else "FAIL"
        print(f"  {query_type:<30} {count:>3} / {EXPECTED_PER_TYPE}  {mark}")
        if count != EXPECTED_PER_TYPE:
            failures.append(f"{query_type} 数量为 {count}，应为 {EXPECTED_PER_TYPE}")
    extra_types = set(type_counts) - set(EXPECTED_TYPES)
    if extra_types:
        failures.append(f"存在未知 query_type: {sorted(extra_types)}")
    print(f"  类目覆盖数（category）: {len(categories)}")
    print(f"  主目标品牌数          : {len(brands)}")
    dummy_main = sum(
        1 for r in rows
        if (r.get("metadata") or {}).get("product_id", "").startswith("p_dummyjson_")
    )
    print(f"  p_dummyjson 主目标数  : {dummy_main}/{len(rows)} = {pct(dummy_main / len(rows))}")

    # 2. 唯一性
    print("\n-- 2. query 唯一性 --")
    print(f"  唯一 query: {len(query_seen)}/{len(rows)}")
    if duplicate_queries:
        for query, first, second in duplicate_queries:
            print(f"  FAIL 重复: {first} / {second}: {query}")
            failures.append(f"重复 query: {query}")
    else:
        print("  OK 120/120 全部唯一")

    # 3. 真值存在性
    print("\n-- 3. expected_product_ids 存在性 --")
    total_expected = 0
    missing = []
    qassoc = []
    for row in rows:
        for product_id in row.get("expected_product_ids") or []:
            total_expected += 1
            if product_id not in catalog:
                missing.append((row.get("id"), product_id))
            if str(product_id).startswith("qassoc_"):
                qassoc.append((row.get("id"), product_id))
    hit_rate = (total_expected - len(missing)) / total_expected if total_expected else 0
    print(f"  真值引用总数: {total_expected}；命中: {total_expected - len(missing)}；命中率: {pct(hit_rate)}")
    if missing:
        for case_id, product_id in missing:
            print(f"  FAIL {case_id}: {product_id} 不在 active 目录")
            failures.append(f"{case_id} 真值不存在: {product_id}")
    else:
        print("  OK 100% 命中 301 个 active 商品")
    if qassoc:
        failures.append(f"真值包含 RAG 测试占位商品: {qassoc}")

    # 4. 品牌泄漏与品牌出现率
    print("\n-- 4. 品牌字面检查 --")
    no_brand_leaks = []
    brand_in_query = 0
    brand_by_type = defaultdict(lambda: [0, 0])
    for row in rows:
        query = row.get("query", "")
        main_brand = (row.get("metadata") or {}).get("brand", "")
        hit = contains_brand(query, main_brand)
        brand_by_type[row.get("query_type")][1] += 1
        if hit:
            brand_in_query += 1
            brand_by_type[row.get("query_type")][0] += 1
        if row.get("query_type") == "no_brand_scenario":
            common = find_common_brand_words(query)
            if hit or common:
                no_brand_leaks.append((row.get("id"), query, sorted(brand_tokens(main_brand)), common))
    ratio = brand_in_query / len(rows) if rows else 0
    print(f"  no_brand_scenario 品牌泄露: {len(no_brand_leaks)}（必须为 0）")
    for case_id, query, target_tokens, common in no_brand_leaks:
        print(f"  FAIL {case_id}: {query} | target={target_tokens} common={common}")
        failures.append(f"no_brand 泄露品牌: {case_id}")
    print(f"  brand_in_query: {brand_in_query}/{len(rows)} = {pct(ratio)}（上限 {pct(BRAND_RATIO_LIMIT)}）")
    if ratio > BRAND_RATIO_LIMIT:
        failures.append(f"品牌字面出现率 {pct(ratio)} 超过 {pct(BRAND_RATIO_LIMIT)}")
    for query_type in EXPECTED_TYPES:
        hit, total = brand_by_type[query_type]
        print(f"    {query_type:<30} {hit:>2}/{total:<2}")

    # 5. 长度与多真值
    print("\n-- 5. 长度与真值规模 --")
    buckets = Counter()
    for length in lengths:
        if length <= 12:
            buckets["8-12"] += 1
        elif length <= 16:
            buckets["13-16"] += 1
        elif length <= 20:
            buckets["17-20"] += 1
        elif length <= 24:
            buckets["21-24"] += 1
        else:
            buckets["25-32"] += 1
    print(f"  长度: min={min(lengths)} max={max(lengths)} avg={statistics.mean(lengths):.1f}")
    print("  分布: " + "，".join(f"{key} 字 {buckets[key]} 题" for key in ("8-12", "13-16", "17-20", "21-24", "25-32")))
    over = [(row.get("id"), len(row.get("query", "")), row.get("query")) for row in rows if not (MIN_LEN <= len(row.get("query", "")) <= MAX_LEN)]
    if over:
        for case_id, length, query in over:
            print(f"  FAIL {case_id} 长度 {length}: {query}")
            failures.append(f"{case_id} 长度越界")
    print(f"  多真值题: {multi_truth}/{len(rows)} = {pct(multi_truth / len(rows))}")

    # 6. long_tail 覆盖
    print("\n-- 6. long_tail_catalog 覆盖 --")
    long_tail = [row for row in rows if row.get("query_type") == "long_tail_catalog"]
    long_tail_categories = {row.get("category") for row in long_tail}
    long_tail_dummy = sum(
        1 for row in long_tail
        if (row.get("metadata") or {}).get("product_id", "").startswith("p_dummyjson_")
    )
    print(f"  子类目数: {len(long_tail_categories)}（要求 >= 8）")
    print(f"  p_dummyjson 目标: {long_tail_dummy}/{len(long_tail)} = {pct(long_tail_dummy / len(long_tail))}")
    print("  子类目: " + "，".join(sorted(long_tail_categories)))
    if len(long_tail_categories) < 8:
        failures.append(f"long_tail 子类目仅 {len(long_tail_categories)} 个，要求 >= 8")
    if long_tail_dummy != len(long_tail):
        failures.append("long_tail 存在非 p_dummyjson 目标")

    # 7. 字段/ID 小检查
    print("\n-- 7. 结构检查 --")
    print(f"  缺失字段: {len(missing_fields)}；top_k 非 10: {len(bad_topk)}；真值规模越界: {len(bad_expected_size)}；ID 格式异常: {len(bad_ids)}")
    print(f"  真值重复: {len(duplicate_expected)}；元数据不一致: {len(metadata_mismatch)}；类目不一致: {len(category_mismatch)}")
    print(f"  重复品牌词: {len(repeated_brand)}；孤立 The: {len(standalone_the)}")
    if missing_fields:
        failures.append(f"缺失字段: {missing_fields[:5]}")
    if bad_topk:
        failures.append(f"top_k 非 10: {bad_topk}")
    if bad_expected_size:
        failures.append(f"真值规模越界: {bad_expected_size}")
    if bad_ids:
        failures.append(f"ID 格式异常: {bad_ids}")
    if duplicate_expected:
        failures.append(f"单题真值重复: {duplicate_expected}")
    if metadata_mismatch:
        failures.append(f"metadata 与目录不一致: {metadata_mismatch[:5]}")
    if category_mismatch:
        failures.append(f"category 与目录不一致: {category_mismatch[:5]}")
    if repeated_brand:
        failures.append(f"query 重复品牌词: {repeated_brand}")
    if standalone_the:
        failures.append(f"query 出现孤立 The: {standalone_the}")

    # 8. 每类随机抽样
    print("\n" + "=" * 78)
    print(f"随机抽样（每类 {args.samples_per_type} 题，seed={args.seed}）")
    print("=" * 78)
    rng = random.Random(args.seed)
    by_type = defaultdict(list)
    for row in rows:
        by_type[row["query_type"]].append(row)
    for query_type in EXPECTED_TYPES:
        print(f"\n[{query_type}]")
        sample = rng.sample(by_type[query_type], min(args.samples_per_type, len(by_type[query_type])))
        sample.sort(key=lambda row: row["id"])
        for row in sample:
            metadata = row.get("metadata") or {}
            print(f"- {row['id']} | {row['query']}")
            print(f"  expected: {row['expected_product_ids']}")
            print(f"  target  : {metadata.get('brand')} / {metadata.get('title')}")
            print(f"  rationale: {row['rationale']}")

    # 9. 结论
    print("\n" + "=" * 78)
    if warnings:
        for warning in warnings:
            print(f"WARN: {warning}")
    if failures:
        print(f"FAIL: {len(failures)} 项未通过")
        for failure in failures:
            print(f"  - {failure}")
        return 1
    print("PASS: 120 题全部通过离线质量门槛")
    return 0


if __name__ == "__main__":
    sys.exit(main())
