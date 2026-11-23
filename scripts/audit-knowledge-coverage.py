#!/usr/bin/env python3
"""Read-only original-run and catalog provenance audit; no application bootstrap."""
import argparse,datetime,hashlib,json,pathlib,subprocess
root=pathlib.Path(__file__).resolve().parents[1]
p=argparse.ArgumentParser(description=__doc__);p.add_argument('--mysql-option-file',type=pathlib.Path,required=True);p.add_argument('--database',required=True);p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/knowledge-coverage/original-trace');a=p.parse_args();a.out.mkdir(parents=True,exist_ok=True)
run='run_1793864657055300000'
query=f"""START TRANSACTION READ ONLY;
SELECT JSON_OBJECT('kind','run','run_id',ar.run_id,'status',ar.status,'question',um.content,'generation',ar.generation_json,'answer_chars',CHAR_LENGTH(ar.content)) FROM agent_runs ar JOIN user_messages um ON um.message_id=ar.message_id WHERE ar.run_id='{run}';
SELECT JSON_OBJECT('kind','trace','event_id',trace_event_id,'stage',stage,'event_type',event_type,'status',status,'metadata',metadata_json) FROM agent_trace_events WHERE run_id='{run}' ORDER BY created_at,trace_event_id;
SELECT JSON_OBJECT('kind','product','product_id',product_id,'name',name,'brand',brand,'merchant_id',merchant_id,'status',status,'attributes',attributes_json) FROM products WHERE product_id IN ('p_digital_006','p_digital_012');
SELECT JSON_OBJECT('kind','chunk','chunk_id',chunk_id,'title',title,'source',source,'document_id',document_id,'content_origin',content_origin,'content',COALESCE(NULLIF(content,''),snippet),'has_full_content',content IS NOT NULL AND content<>'') FROM knowledge_chunks WHERE source IN ('p_digital_006','p_digital_012') ORDER BY chunk_id;
SELECT JSON_OBJECT('kind','document','document_id',document_id,'product_id',product_id,'merchant_id',merchant_id,'status',status,'doc_type',doc_type,'title',title,'created_at',created_at,'updated_at',updated_at,'content',content) FROM knowledge_documents WHERE product_id IN ('p_digital_006','p_digital_012') OR document_id LIKE 'p_digital_006_doc_%' OR document_id LIKE 'p_digital_012_doc_%' ORDER BY document_id;
SELECT JSON_OBJECT('kind','schema','product_link_state_available',COUNT(*)>0) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND COLUMN_NAME='product_link_state';
ROLLBACK;"""
r=subprocess.run([str(root/'.local/tools/mysql/bin/mysql'),'--defaults-extra-file='+str(a.mysql_option_file.resolve()),'--default-character-set=utf8mb4','--batch','--raw','--skip-column-names',a.database,'-e',query],capture_output=True,text=True)
if r.returncode:raise SystemExit('read-only audit failed; raw error/credentials omitted')
rows=[json.loads(l) for l in r.stdout.splitlines() if l.strip()];out={'recorded_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),'validation_kind':'original_real_trace_read_only_not_replayed','sql_mode':'READ ONLY SELECT + ROLLBACK','schema_capabilities':None,'run':None,'tools':[],'models':[],'products':[],'chunks':[],'documents':[]}
for row in rows:
 kind=row.pop('kind')
 if kind=='schema':out['schema_capabilities']=row
 elif kind=='run':out['run']=row
 elif kind=='trace':
  m=row.pop('metadata') or {};m=json.loads(m) if isinstance(m,str) else m
  if row['stage']=='tools':
   row['arguments']=m.get('arguments');obs=m.get('observation') or m
   row['observation']={k:obs[k] for k in ('tool','ok','message','error','product_ids','candidate_product_ids','dropped_product_ids','chunk_ids','relevance_status','relevance_reason') if k in obs}
   result=obs.get('result') or {};row['result']={k:result[k] for k in ('execution_status','evidence_status','channels','product_id','document_scope','document_evidence_partial','retrieval_attempts','evidence_budget') if k in result}
   row['items']=[{k:v for k,v in x.items() if k in ('chunk_id','title','source','document_id','product_id','content_origin','name','brand')} for x in result.get('items',[]) if isinstance(x,dict)]
   out['tools'].append(row)
  elif row['stage'].startswith(('react.step.','llm.','model.')) or 'budget' in m:
   row['summary']={k:m[k] for k in ('role','model','status','attempt','retry_count','context','budget','prompt_chars','protocol_complete','termination_reason') if k in m};out['models'].append(row)
 elif kind=='product':out['products'].append(row)
 else:
  body=row.pop('content') or '';row.update(content_chars=len(body),content_sha256=hashlib.sha256(body.encode()).hexdigest(),content_preview=body[:100])
  out['chunks' if kind=='chunk' else 'documents'].append(row)
# This proposal compares exported hashes of complete DB strings, never source alone.
# The runtime/maintenance command also rechecks explicit state under locks.
docs={d['document_id']:d for d in out['documents']};products={v['product_id']:v for v in out['products']};proposal=[]
for c in out['chunks']:
    expected=c['chunk_id'].replace('_ck_','_doc_');d=docs.get(expected);product=products.get(c['source']);status='missing_material';reason='missing_paired_import_document'
    if d:
        status='recoverable_pending_state_review';reason='known_import_id_full_text_hash_owner_match'
        if c['document_id'] not in (None,'',expected) or d['product_id'] not in (None,'',c['source']):status='conflict';reason='explicit_relation_conflict'
        elif not product or d['merchant_id']!=product['merchant_id'] or c['content_sha256']!=d['content_sha256']:status='conflict';reason='owner_or_full_text_hash_mismatch'
        elif d['status']!='indexed' or product['status']!='active':status='skipped';reason='unavailable'
        elif d['created_at']!=d['updated_at']:status='unknown_source';reason='historical_association_state_unverified'
    proposal.append({'chunk_id':c['chunk_id'],'document_id':expected,'product_id':c['source'],'status':status,'reason':reason})
out['readonly_repair_proposal']={'applied':False,'items':proposal,'counts':{status:sum(v['status']==status for v in proposal) for status in sorted(set(v['status'] for v in proposal))},'limitation':'Historical explicit unlinks before a durable marker cannot be inferred; check audit/state before enabling compatibility or repair.'}
(a.out/'evidence.json').write_text(json.dumps(out,ensure_ascii=False,indent=2)+'\n')
print(json.dumps({'run_id':run,'tools':len(out['tools']),'chunks':len(out['chunks']),'documents':len(out['documents']),'schema_capabilities':out['schema_capabilities'],'readonly_proposal_counts':out['readonly_repair_proposal']['counts'],'applied':False},ensure_ascii=False,indent=2))
