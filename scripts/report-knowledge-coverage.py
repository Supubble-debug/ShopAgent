#!/usr/bin/env python3
"""Index completed original-trace audit, synthetic-provider/real-MySQL validations."""
import argparse,datetime,json,pathlib,re
root=pathlib.Path(__file__).resolve().parents[1];p=argparse.ArgumentParser(description=__doc__);p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/knowledge-coverage');a=p.parse_args();out=a.out.resolve()
summary=json.loads((out/'final/mysql-race-summary.json').read_text());original=json.loads((out/'original-trace/evidence.json').read_text());cases=out/'final/cases/mysql-race'
rows=[]
for line in (out/'final/mysql-race-tests.jsonl').read_text().splitlines():
 try:r=json.loads(line)
 except ValueError:continue
 if r.get('Test','').startswith('TestKnowledgeCoverage') and r.get('Action') in ('pass','fail','skip'):rows.append({k:r[k] for k in ('Test','Action','Elapsed','Package') if k in r})
scenarios=[]
for f in sorted(cases.glob('TestKnowledgeCoverageActualModelInputAndTerminalMySQL-*.json')):
 data=json.loads(f.read_text());sources=[]
 for tr in data['tool_traces']:
  meta=json.loads(tr['metadata_json']);obs=meta.get('observation') or {};result=obs.get('result') or {}
  sources.append({'tool':tr['event_type'],'arguments':meta.get('arguments'),'execution_status':result.get('execution_status'),'evidence_status':result.get('evidence_status'),'coverage':result.get('coverage'),'items':[{k:x.get(k) for k in ('chunk_id','document_id','evidence_path','applicability','authority','evidence_kind')} for x in result.get('items',[])]})
 scenarios.append({'scenario':data['scenario'],'stream_calls':data['stream_calls'],'actual_tool_calls':data['tool_calls'],'business_operations':data['business_operations'],'generation':data['terminal']['generation'],'run_status':data['terminal']['run_status'],'sources':sources,'evidence_file':str(f.relative_to(root))})
budget=[x['summary']['budget'] for x in original['models'] if 'budget' in x['summary']]
tap=(out/'client-tests.tap').read_text();counts={k:int(re.search(r'^# '+k+r' (\d+)$',tap,re.M).group(1)) for k in ('tests','pass','fail')}
report={'recorded_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),'fixture_cleanup':json.loads((out/'fixture-cleanup.json').read_text()) if (out/'fixture-cleanup.json').exists() else None,'scope':{'paid_models':False,'business_database_writes':False,'business_backfill_executed':False,'nacos_modified':False,'deployed':False,'real_model_semantic_acceptance':'not_performed'},'original_real_trace':{'run':original['run'],'tool_calls':len(original['tools']),'old_chunks':len(original['chunks']),'old_documents':len(original['documents']),'schema_capabilities':original['schema_capabilities'],'readonly_proposal':original['readonly_repair_proposal'],'budget_attempts':[b.get('attempt') for b in budget],'recovery_retry_counts':[b.get('retry_count') for b in budget],'evidence_file':'original-trace/evidence.json'},'red_baseline':json.loads((out/'red/mysql-summary.json').read_text()),'final_backend':summary,'focused_matrix':rows,'scenarios':scenarios,'real_mysql_backfill_transactions':json.loads((cases/'TestKnowledgeCoverageAuditIdempotenceConcurrencyAndStableReferencesMySQL.json').read_text()),'client_tests':counts,'android_tests':(out/'android-tests.txt').read_text().strip(),'regression_anomaly':{'timeout_run':json.loads((out/'full-timeout/mysql-race-summary.json').read_text()),'diagnostic_and_cleanup':json.loads((out/'subscription-timeout-cleanup.json').read_text()),'targeted_race_repeat':json.loads((out/'subscription-rerun/mysql-race-summary.json').read_text()),'root_cause':'not_determined','production_subscription_logic_changed':False},'prompt_provenance':json.loads((out/'prompt-audit/report.json').read_text())}
(out/'results.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
if summary['exit_code'] or counts['fail']:raise SystemExit('validation failed; evidence retained')
print(json.dumps({'backend':summary['test_items_including_subtests'],'focused_matrix_items':len(rows),'scenarios':[{'name':v['scenario'],'model_calls':v['stream_calls'],'tool_calls':v['actual_tool_calls'],'status':v['run_status']} for v in scenarios],'backfill_physical_mutations':report['real_mysql_backfill_transactions']['physical_mutations'],'clients':counts},ensure_ascii=False,indent=2))
