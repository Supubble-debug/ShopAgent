#!/usr/bin/env python3
"""Build machine-readable evidence index from completed local validations."""
import argparse,datetime,hashlib,json,pathlib,re
root=pathlib.Path(__file__).resolve().parents[1]
p=argparse.ArgumentParser(description=__doc__);p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/terminal-product-inquiry');a=p.parse_args();out=a.out.resolve()
original=root/'outputs/终端重复输出与MacBook误判-20261105';events=json.loads((original/'replay-events.json').read_text())
def sha(p):return hashlib.sha256(p.read_bytes()).hexdigest()
def body(text):return text.split('AI 正在处理……\n',1)[1].split('\n[生成状态]',1)[0]
before=body((out/'terminal-before.txt').read_text());after=body((out/'terminal-after.txt').read_text())
expected=''.join(e.get('delta','') for e in events if e['type']=='text_delta')
actual_after=after.split('\n可继续问：')[0]
tap=(out/'terminal-tests.tap').read_text()
def tap_count(name):
    m=re.search(r'^# '+name+r' (\d+)$',tap,re.M);return int(m.group(1)) if m else None
summary=json.loads((out/'backend-final/mysql-race-summary.json').read_text())
rows=[]
for line in (out/'backend-final/mysql-race-tests.jsonl').read_text().splitlines():
    try:r=json.loads(line)
    except ValueError:continue
    if r.get('Test') and r.get('Action') in ('pass','fail','skip') and re.match(r'^Test(ProductInquiry|ProductNegative|MemorySource|Read|Context|ActionIdentity|CoreOperation|Phase3)',r['Test']):rows.append({'test':r['Test'],'status':r['Action'],'package':r['Package'],'elapsed_seconds':r.get('Elapsed')})
cases=out/'backend-final/cases/mysql-race'
inquiries=[]
for file in sorted(cases.glob('TestProduct*.json')):
    data=json.loads(file.read_text());entry={'file':str(file.relative_to(root)),'validation_kind':data['validation_kind']}
    for key in ('database','mysql_version','business_operation_count','business_operations','business_tool_operations','model_stream_calls','with_bad_assistant_history'): 
        if key in data:entry[key]=data[key]
    inquiries.append(entry)
recovery=json.loads((cases/'TestContextRecoveryAfterCommittedAddAndReplayMySQL-recover.json').read_text())
report={'recorded_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),
 'scope':{'paid_model_calls':0,'business_database_writes':0,'nacos_writes':0,'deployed':False,'real_model_semantic_acceptance':'not_performed'},
 'original_trace':{'validation_kind':'original_real_trace_preexisting_read_only_evidence','client_message_id':'terminal_847c631a-6f4e-448f-b7df-5870416d36b6','run_id':'run_1793846057996251000','previous_run_id':'run_1793845998130583000','evidence_file':str((original/'evidence.json').relative_to(root)),'evidence_sha256':sha(original/'evidence.json')},
 'terminal':{'validation_kind':'original_real_sse_events_offline_replay_against_actual_chat_user','events':len(events),'replay_sha256':sha(original/'replay-events.json'),'text_delta_events':sum(e['type']=='text_delta' for e in events),'content_text_events':sum(e['type']=='content_delta' and e.get('part',{}).get('type')=='text' for e in events),'one_body_runes':len(expected),'before_stream_body_runes':len(before.split('\n可继续问：')[0]),'after_stream_body_runes':len(actual_after),'before_snapshot_full_reprint':before.count('[完整回答，替换此前内容]'),'after_snapshot_full_reprint':after.count('[完整回答，替换此前内容]'),'after_matches_text_delta_outer_whitespace_normalized':actual_after.strip()==expected.strip(),'tests':tap_count('tests'),'passed':tap_count('pass'),'failed':tap_count('fail'),'before_file':'terminal-before.txt','after_file':'terminal-after.txt','fact_correction_applied_to_old_replay':False},
 'backend':summary,'focused_matrix':rows,'catalog_and_source_evidence':inquiries,
 'existing_transaction_and_resubscribe_regression':{k:recovery[k] for k in ('database','mysql_version','physical_cart_mutations','operations','recovery_retries','all_model_calls_before_replay','all_model_calls_after_replay','new_action_refs','quantity_before','quantity_after')},
 'prompt_provenance':json.loads((out/'prompt-audit/report.json').read_text())}
(out/'results.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
if summary['exit_code'] or report['terminal']['failed'] or not report['terminal']['after_matches_text_delta_outer_whitespace_normalized']:raise SystemExit('validation unsuccessful; evidence index retained')
print(json.dumps({'backend':summary['test_items_including_subtests'],'terminal':report['terminal'],'catalog_case_files':len(inquiries)},ensure_ascii=False,indent=2))
