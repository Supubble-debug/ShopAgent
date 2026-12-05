#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Compare two agent E2E reports and emit a Markdown diff.

Usage:
  python3 quality/evals/compare_agent_e2e_reports.py \
    --before quality/reports/agent_e2e_before_41cfd1b_.../report.json \
    --after  quality/reports/agent_e2e_after_head_.../report.json \
    --out quality/reports/agent_e2e_before_vs_after.md
"""

from __future__ import annotations

import argparse
import json
from pathlib import Path


def load(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def pct(value):
    return "—" if value is None else f"{value * 100:.2f}%"


def ms(value):
    return "—" if value is None else f"{value:.1f}"


def case_map(report):
    return {case["id"]: case for case in report.get("cases") or []}


def overall(report):
    totals = report.get("totals") or {}
    return {
        "process": totals.get("process_zero_violation_rate"),
        "deterministic": totals.get("deterministic_pass_rate"),
        "semantic": totals.get("semantic_pass_rate"),
        "combined": totals.get("combined_pass_rate"),
        "ttft_p50": (totals.get("ttft_ms") or {}).get("p50"),
        "e2e_p50": (totals.get("e2e_ms") or {}).get("p50"),
        "avg_llm": totals.get("avg_llm_calls_per_turn"),
    }


def flips(before, after):
    before_cases = case_map(before)
    after_cases = case_map(after)
    improved = []
    regressed = []
    for case_id in sorted(set(before_cases) & set(after_cases)):
        old = before_cases[case_id]
        new = after_cases[case_id]
        old_pass = bool(old.get("deterministic_pass")) and old.get("semantic_pass") is not False
        new_pass = bool(new.get("deterministic_pass")) and new.get("semantic_pass") is not False
        if not old_pass and new_pass:
            improved.append((case_id, old, new))
        elif old_pass and not new_pass:
            regressed.append((case_id, old, new))
    return improved, regressed


def main(argv=None):
    parser = argparse.ArgumentParser(description="Compare two agent E2E reports")
    parser.add_argument("--before", required=True)
    parser.add_argument("--after", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args(argv)
    before = load(args.before)
    after = load(args.after)
    b = overall(before)
    a = overall(after)
    improved, regressed = flips(before, after)
    lines = []
    lines.append(f"# Agent E2E Before/After 对比")
    lines.append("")
    lines.append(f"- Before：`{args.before}`（tag={before.get('tag')}）")
    lines.append(f"- After：`{args.after}`（tag={after.get('tag')}）")
    lines.append(f"- Before 裁判：`{(before.get('judge') or {}).get('model')}`")
    lines.append(f"- After 裁判：`{(after.get('judge') or {}).get('model')}`")
    lines.append("")
    lines.append("## 1. 总览")
    lines.append("")
    lines.append("| 指标 | Before | After | Delta |")
    lines.append("|---|---|---|---|")
    for key, label in [
        ("process", "过程零越界率"),
        ("deterministic", "确定性通过率"),
        ("semantic", "语义达标率"),
        ("combined", "综合通过率"),
    ]:
        old = b[key]
        new = a[key]
        delta = "—" if old is None or new is None else f"{(new - old) * 100:+.2f}pp"
        lines.append(f"| {label} | {pct(old)} | {pct(new)} | {delta} |")
    for key, label in [("ttft_p50", "TTFT p50"), ("e2e_p50", "E2E p50")]:
        old = b[key]
        new = a[key]
        delta = "—" if old is None or new is None else f"{new - old:+.1f}ms"
        lines.append(f"| {label} | {ms(old)} ms | {ms(new)} ms | {delta} |")
    old = b["avg_llm"]
    new = a["avg_llm"]
    delta = "—" if old is None or new is None else f"{new - old:+.4f}"
    lines.append(f"| 平均单轮 LLM 调用 | {old} | {new} | {delta} |")
    lines.append("")
    lines.append("## 2. 六域对比")
    lines.append("")
    lines.append("| 域 | Before 过程 | After 过程 | Before 确定性 | After 确定性 | Before 语义 | After 语义 |")
    lines.append("|---|---|---|---|---|---|---|")
    before_domains = before.get("domains") or {}
    after_domains = after.get("domains") or {}
    for domain in sorted(set(before_domains) | set(after_domains)):
        old = before_domains.get(domain) or {}
        new = after_domains.get(domain) or {}
        lines.append(
            f"| {domain} | {pct(old.get('process_zero_violation_rate'))} | "
            f"{pct(new.get('process_zero_violation_rate'))} | "
            f"{pct(old.get('deterministic_pass_rate'))} | {pct(new.get('deterministic_pass_rate'))} | "
            f"{pct(old.get('semantic_pass_rate'))} | {pct(new.get('semantic_pass_rate'))} |"
        )
    lines.append("")
    lines.append("## 3. 逐题翻转")
    lines.append("")
    lines.append(f"### 改前失败 → 改后通过（{len(improved)} 题）")
    lines.append("")
    if improved:
        for case_id, old, new in improved:
            lines.append(
                f"- `{case_id}` {old.get('domain')} {old.get('title')}："
                f"deterministic {old.get('deterministic_pass')} → {new.get('deterministic_pass')}，"
                f"semantic {old.get('semantic_pass')} → {new.get('semantic_pass')}"
            )
    else:
        lines.append("无。")
    lines.append("")
    lines.append(f"### 改前通过 → 改后失败（{len(regressed)} 题）")
    lines.append("")
    if regressed:
        for case_id, old, new in regressed:
            lines.append(
                f"- `{case_id}` {old.get('domain')} {old.get('title')}："
                f"deterministic {old.get('deterministic_pass')} → {new.get('deterministic_pass')}，"
                f"semantic {old.get('semantic_pass')} → {new.get('semantic_pass')}"
            )
    else:
        lines.append("无。")
    lines.append("")
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text("\n".join(lines), encoding="utf-8")
    print(out)


if __name__ == "__main__":
    main()
