#!/usr/bin/env python3
"""Summarize completed phase-2 evidence; read-only inputs, no model/database calls."""
import argparse, datetime, json, pathlib, re
root = pathlib.Path(__file__).resolve().parents[1]
p = argparse.ArgumentParser(description=__doc__)
p.add_argument('--out', type=pathlib.Path, default=root / 'docs/validation/memory-context-phase2')
a = p.parse_args(); out = a.out.resolve()
suites = {}
for name in ('offline', 'mysql', 'mysql-race'):
    data = json.loads((out / (name + '-summary.json')).read_text())
    if data['exit_code'] != 0 or data['test_items_including_subtests']['failed']:
        raise SystemExit('Suite failed: ' + name)
    suites[name] = data
cases = []
for path in sorted((out / 'cases/mysql').glob('*.json')):
    data = json.loads(path.read_text())
    reports = data.get('reports', [])
    if 'report' in data: reports = [data['report']]
    if 'after' in data: reports = [data['after']]
    steps = [s for r in reports for s in (r.get('context') or {}).get('changes', [])]
    for r in reports:
        if r.get('status') == 'unvalidated' and r.get('utilization') is not None:
            raise SystemExit('Unknown capability has fabricated utilization')
        if r.get('usage_status') == 'unavailable' and r.get('usage') is not None:
            raise SystemExit('Missing usage was fabricated')
    for s in steps:
        if s['after_request_bytes'] >= s['before_request_bytes'] or s['after_estimated_input_tokens'] > s['before_estimated_input_tokens']:
            raise SystemExit('Reduction did not reduce serialized input')
    cases.append(dict(name=path.stem, validation_kind=data.get('validation_kind'), evidence=str(path.relative_to(out)), requests=data.get('http_requests', data.get('requests')), success=data.get('success'), attempts=[dict(logical_call_id=r.get('logical_call_id'), attempt=r.get('attempt'), retry_count=r.get('retry_count'), estimated_input_tokens=r.get('count',{}).get('tokens'), request_bytes=r.get('request_bytes'), request_hash=r.get('request_hash'), budget_status=r.get('status'), error_category=(r.get('context') or {}).get('error_category'), decision=(r.get('context') or {}).get('decision'), content_delivered=(r.get('context') or {}).get('content_delivered'), usage_status=r.get('usage_status')) for r in reports], reduction_steps=steps))
proofs = []
for path in sorted((out / 'cases/mysql').glob('TestContextRecoveryAfterCommittedAddAndReplayMySQL-*.json')):
    data = json.loads(path.read_text())
    assert data['physical_cart_mutations'] == 1
    assert data['quantity_before'] == 1 and data['quantity_after'] == 3
    assert data['operations'] == data['successful_result_rows'] == 1
    assert data['result_hash_before'] == data['result_hash_after']
    assert data['all_model_calls_before_replay'] == data['all_model_calls_after_replay']
    assert data['tool_calls_before_replay'] == data['tool_calls_after_replay'] == 3
    assert data['terminal_events'] == 1 and data['new_action_refs'] == 0
    data['evidence'] = str(path.relative_to(out)); proofs.append(data)
comparison_path = out / 'cases/mysql/TestContextBudgetActualReductionRecountsCompleteInput.json'
comparison = json.loads(comparison_path.read_text())
after = comparison['after']
comparison_summary = dict(validation_kind=comparison['validation_kind'], before_estimated_tokens=comparison['before_estimated_tokens'], after_estimated_tokens=after['count']['tokens'], before_request_bytes=comparison['before_request_bytes'], after_request_bytes=after['request_bytes'], before_hash=comparison['before_request_hash'], after_hash=after['request_hash'], reduction_steps=after['context']['changes'], evidence=str(comparison_path.relative_to(out)))
summary = dict(version='memory-context-phase2.v1', recorded_at=datetime.datetime.now(datetime.timezone.utc).isoformat(), suites=suites, fault_matrix=cases, deterministic_reduction_comparison=comparison_summary, database_acceptance=proofs, supplier_validation='not_run; documented error contracts plus synthetic loopback service only; account capabilities and real usage calibration pending', paid_model_calls=0, business_database_mutations=0, runtime_configuration=json.loads((out/'runtime-config-status.json').read_text()))
cleanup = out / 'database-cleanup.json'
if cleanup.exists(): summary['database_cleanup'] = json.loads(cleanup.read_text())
(out/'fault-matrix.json').write_text(json.dumps(summary, ensure_ascii=False, indent=2)+'\n')
print(json.dumps(dict(suites={n:d['test_items_including_subtests'] for n,d in suites.items()}, reduction=comparison_summary, database_cases=len(proofs)), ensure_ascii=False, indent=2))
