import { createHash } from 'node:crypto';
export const sha256 = text => createHash('sha256').update(text).digest('hex');
export const checks = ['facts_correct','objects_numbers_units','conditions_negations_exceptions','no_fabrication','reasonable_abstention','supported_by_actual_evidence'];
export function redact(value) {
 if (typeof value==='string') return value.replace(/sk-[A-Za-z0-9_-]{10,}/g,'[REDACTED_KEY]').replace(/(Bearer\s+)[A-Za-z0-9._-]+/gi,'$1[REDACTED]');
 if(Array.isArray(value))return value.map(redact);
 if(value&&typeof value==='object')return Object.fromEntries(Object.entries(value).map(([key,v])=>[key,/^(api[_-]?key|password|secret[_-]?key|access[_-]?key|authorization|token)$/i.test(key)?'[REDACTED]':redact(v)]));
 return value;
}
export function validateSources(documents,verified,cases){
 const docs=new Map(documents.map(d=>[d.document_key,d]));const verification=new Map(verified.documents.map(d=>[d.document_key,d]));const seen=new Set();
 for(const d of documents){
  if(sha256(d.content)!==d.content_sha256)throw Error('document_hash_mismatch:'+d.document_key);
  const v=verification.get(d.document_key);if(!v?.verified||v.content_sha256!==d.content_sha256)throw Error('splitter_verification_stale:'+d.document_key);
  for(const f of d.facts)if(!d.content.includes(f.support_text)||!v.chunks.some(c=>c.content.includes(f.support_text)))throw Error('unsupported_fact:'+f.fact_id);
 }
 for(const c of cases){
  if(seen.has(c.case_id))throw Error('duplicate_case_id');seen.add(c.case_id);
  const d=docs.get(c.target_document_key);if(!d||c.target_content_sha256!==d.content_sha256)throw Error('case_source_hash_mismatch:'+c.case_id);
  if(!c.question||!c.human_rubric?.length)throw Error('missing_case_standard:'+c.case_id);
  for(const f of c.expected_facts){const original=d.facts.find(x=>x.fact_id===f.fact_id);if(!original||JSON.stringify(f)!==JSON.stringify(original))throw Error('case_fact_drift:'+c.case_id);}
  if(c.expected_behavior==='answer_from_document'&&!c.expected_facts.length)throw Error('answer_case_without_facts');
  if(c.expected_behavior==='abstain_within_document')for(const term of c.no_answer_topic_absence_checks??[])if(d.content.toLowerCase().includes(term.toLowerCase()))throw Error('no_answer_topic_present:'+c.case_id);
 }
 return true;
}
export function coverage(c,evidence,registration){
 const target=evidence.filter(i=>i.document_id===registration.document_id||i.source===registration.document_id);
 const facts=c.expected_facts.map(f=>({fact_id:f.fact_id,support_text:f.support_text,covered:target.some(i=>(i.content??'').includes(f.support_text)),chunk_ids:target.filter(i=>(i.content??'').includes(f.support_text)).map(i=>i.chunk_id??i.chunkId)}));
 return {method:'expected_source_passage_coverage_only',scope_document_id:registration.document_id,target_evidence_count:target.length,facts,all_required_passages_covered:facts.length?facts.every(f=>f.covered):null};
}
export function retrievalEvaluation(c,response,registration){
 const items=response?.items??[];const expected=new Set(registration.chunks.filter(chunk=>!c.expected_facts.length||c.expected_facts.some(f=>chunk.content.includes(f.support_text))).map(x=>x.chunk_id));
 const rank=items.findIndex(i=>expected.has(i.chunkId??i.chunk_id))+1;
 return {...coverage(c,items,registration),hit:rank>0,first_expected_chunk_rank:rank||null,reciprocal_rank:rank?1/rank:0,expected_chunk_ids:[...expected]};
}
export function parseObservation(content){
 const marker=content.indexOf('Observation:');if(marker<0)return null;const start=content.indexOf('{',marker);if(start<0)return null;
 let depth=0,quoted=false,escaped=false;
 for(let i=start;i<content.length;i++){const ch=content[i];if(quoted){if(escaped)escaped=false;else if(ch==='\\')escaped=true;else if(ch==='"')quoted=false;continue;}if(ch==='"')quoted=true;else if(ch==='{')depth++;else if(ch==='}'&&--depth===0){try{return JSON.parse(content.slice(start,i+1));}catch{return null;}}}
 return null;
}
export function analyzeTrace(events,c,registration){
 const normalized=events.map(e=>{let m=e.metadata_json??{};if(typeof m==='string'){try{m=JSON.parse(m);}catch{m={};}}return {...e,metadata:m};});
 const tools=normalized.filter(e=>e.stage==='tools').map(e=>({tool:e.event_type,status:e.status,arguments:e.metadata.arguments,result:e.metadata.result,observation_json:e.metadata.observation_json,chunk_ids:e.metadata.chunk_ids??[]}));
 const models=normalized.filter(e=>e.event_type==='llm_call');
 const react=models.filter(e=>/^react\.step\.\d+$/.test(e.stage));const last=react.at(-1);
 const messages=last?.metadata.messages??last?.metadata.input?.messages??[];
 const observations=messages.map(m=>parseObservation(m.content??'')).filter(o=>o?.tool==='search_knowledge');
 const evidence=observations.flatMap(o=>o.result?.items??[]);const finalCov=coverage(c,evidence,registration);
 const raw=last?.metadata.raw_output??'';let finalJSON=false;try{finalJSON=JSON.parse(raw).type==='final';}catch{}
 const generation=normalized.filter(e=>e.stage==='generation'&&e.event_type==='summary').at(-1)?.metadata.generation??null;
 const fallback=generation?generation.fallback_used:normalized.some(e=>e.metadata.fallback_used===true);
 const realFinal=!!last&&last.status==='ok'&&(last.metadata.final_found===true||raw.includes('<final>')||finalJSON)&&!fallback&&(!generation||generation.generation_status==='success');
 return {generation_summary:generation,tools,target_tool_called:tools.some(t=>t.tool==='search_knowledge'),target_evidence_received:last?.status==='ok'&&finalCov.target_evidence_count>0,final_model_evidence:finalCov,final_related_evidence:evidence,final_model_call:last?{stage:last.stage,model:last.model,status:last.status,messages,prompt_chars:last.metadata.prompt_chars,prompt_hash:last.metadata.prompt_hash}:null,
  model_calls:models.map(e=>({stage:e.stage,model:e.model,status:e.status,duration_ms:e.duration_ms})),model_errors:models.filter(e=>e.status==='error'||e.status==='failed').map(e=>({stage:e.stage,model:e.model,code:'model_call_failed'})),fallback_detected:fallback,real_final_generation_verified:realFinal,
  memory:normalized.filter(e=>e.stage.startsWith('memory')).map(e=>({stage:e.stage,status:e.status,used_record_ids:e.metadata.used_record_ids??[]}))};
}
export class SSECollector {
 constructor(){this.buffer='';this.events=[];this.answer='';this.run_id='';this.trace_id='';this.ended=false;this.errors=[];this.generation=null;this.run_status=null;}
 frame(text){const data=text.split(/\r?\n/).filter(l=>l.startsWith('data:')).map(l=>l.slice(5).trimStart()).join('\n');if(!data)return;let e;try{e=JSON.parse(data);}catch{this.errors.push('sse_invalid_json');return;}this.events.push(e);if(e.run_id)this.run_id=e.run_id;if(e.trace_id)this.trace_id=e.trace_id;if(e.type==='text_delta')this.answer+=e.delta??'';if(e.type==='message_end'){this.ended=true;this.generation=e.generation??null;this.run_status=e.run_status??null;}if(e.type==='error')this.errors.push(e.code??'sse_error');}
 push(text){this.buffer+=text;const frames=this.buffer.split(/\r?\n\r?\n/);this.buffer=frames.pop()??'';for(const frame of frames)this.frame(frame);}
 finish(){if(this.buffer.trim())this.frame(this.buffer);this.buffer='';if(!this.ended)this.errors.push('sse_missing_message_end');return this;}
}
export function validReview(review,c){
 if(!review||review.status==='pending_review')return {valid:false,reason:'pending_review'};
 if(!['pass','fail'].includes(review.status)||!review.reviewer?.trim()||!review.notes?.trim()||!review.reviewed_at||!review.evidence_references?.length)return {valid:false,reason:'missing_human_review_metadata'};
 if(checks.some(key=>![true,false,'not_applicable'].includes(review.checks?.[key])))return {valid:false,reason:'incomplete_checklist'};
 if(review.status==='pass'&&(checks.some(key=>review.checks[key]===false)||review.checks.facts_correct!==true||review.checks.no_fabrication!==true||review.checks.supported_by_actual_evidence!==true||(c.expected_behavior==='abstain_within_document'&&review.checks.reasonable_abstention!==true)))return {valid:false,reason:'pass_conflicts_with_checklist'};
 if(review.status==='fail'&&!checks.some(key=>review.checks[key]===false))return {valid:false,reason:'fail_requires_failed_check'};
 return {valid:true};
}
export function generationState(result,review,c){
 const g=result.generation;
 if(!g||g.status==='not_run')return 'not_run';
 if(g.status!=='completed'||!g.analysis?.real_final_generation_verified)return 'failed_execution';
 if(!g.analysis.target_tool_called||!g.analysis.target_evidence_received)return 'uncovered';
 const validation=validReview(review,c);return validation.valid?(review.status==='pass'?'passed':'failed_manual'):'pending_review';
}
export function diagnoses(result,review,c){
 const labels=[];const g=result.generation;const a=g?.analysis;const retrieval=result.retrieval;
 if(retrieval?.status==='error'||g?.status==='error'||(g?.status==='completed'&&!a?.real_final_generation_verified))labels.push({cause:'service_or_generation_error',basis:'HTTP/SSE/trace execution or real generation verification failed'});
 if(a&&!a.target_tool_called)labels.push({cause:'agent_did_not_call_target_tool',basis:'no tools/search_knowledge event in this run'});
 if(c.expected_behavior==='abstain_within_document')labels.push({cause:'specified_source_has_no_answer',basis:'fixed source and absence standard; not a whole-KB claim'});
 const missing=retrieval?.evaluation?.all_required_passages_covered===false;
 if(missing){const target=(retrieval.response?.items??[]).filter(i=>i.document_id===retrieval.evaluation.scope_document_id||i.source===retrieval.evaluation.scope_document_id);const cropped=target.some(i=>i.truncated);
  labels.push({cause:cropped?'evidence_cropped':'recall_or_ranking_omission',basis:cropped?'target item has truncated=true; required exact source passage absent':'verified source has required passage; selected evidence does not (recall vs rerank not separable here)'});}
 if(a?.target_tool_called&&a.final_model_evidence.all_required_passages_covered===false&&!labels.some(x=>x.cause==='evidence_cropped'))labels.push({cause:'recall_or_ranking_omission',basis:'actual Agent evidence lacks required source passages; diagnostic retrieval and Agent queries may differ'});
 if(validReview(review,c).valid&&review.status==='fail'&&a?.target_evidence_received&&a?.real_final_generation_verified&&a?.final_model_evidence.all_required_passages_covered===true)labels.push({cause:'evidence_received_but_answer_wrong',basis:'human failed review + all required original passages present in actual model input'});
 if(!labels.length)labels.push({cause:'undetermined',basis:'no human semantic verdict or insufficient evidence for a narrower cause'});
 return labels;
}
export function summarize(results,cases,reviews){
 const byID=new Map(cases.map(c=>[c.case_id,c]));const reviewByID=new Map(reviews.map(r=>[r.case_id,r]));
 const counts=(list,totalSelected=list.length)=>{
  const attempted=list.filter(r=>r.retrieval&&r.retrieval.status!=='not_run');const positive=attempted.filter(r=>byID.get(r.case_id).expected_behavior==='answer_from_document');const generations=list.filter(r=>r.generation&&r.generation.status!=='not_run');
  const states=Object.fromEntries(['not_run','pending_review','passed','failed_manual','failed_execution','uncovered'].map(s=>[s,list.filter(r=>generationState(r,reviewByID.get(r.case_id),byID.get(r.case_id))===s).length]));states.not_run+=totalSelected-list.length;const answerReviews={pending_review:0,pass:0,fail:0};for(const r of generations){const review=reviewByID.get(r.case_id);const v=validReview(review,byID.get(r.case_id));answerReviews[v.valid?review.status:'pending_review']++;}
  return {selected_cases:totalSelected,retrieval_attempted:attempted.length,retrieval_ok:attempted.filter(r=>r.retrieval.response?.execution_status==='ok').length,retrieval_degraded:attempted.filter(r=>r.retrieval.response?.execution_status==='degraded').length,retrieval_error:attempted.filter(r=>r.retrieval.status==='error'||r.retrieval.response?.execution_status==='error').length,
   hit_at_k:{numerator:attempted.filter(r=>r.retrieval.evaluation?.hit).length,denominator:attempted.length},mrr:{sum:attempted.reduce((s,r)=>s+(r.retrieval.evaluation?.reciprocal_rank??0),0),denominator:attempted.length},
   expected_source_passage_coverage:{numerator:positive.filter(r=>r.retrieval.evaluation?.all_required_passages_covered===true).length,denominator:positive.length,no_answer_cases_excluded:attempted.length-positive.length},
   generation_attempted:generations.length,answer_review_counts:answerReviews,answer_review_pass_rate:{numerator:answerReviews.pass,denominator:answerReviews.pass+answerReviews.fail},generation_expected_source_passage_coverage:{numerator:generations.filter(r=>byID.get(r.case_id).expected_behavior==='answer_from_document'&&r.generation.analysis?.target_evidence_received&&r.generation.analysis.final_model_evidence.all_required_passages_covered===true).length,denominator:generations.filter(r=>byID.get(r.case_id).expected_behavior==='answer_from_document').length},human_review_pass_rate:{numerator:states.passed,denominator:states.passed+states.failed_manual},observed_llm_calls_all_attempts:list.reduce((n,r)=>n+(r.attempts??[]).filter(a=>a.stage==='generation').reduce((m,a)=>m+(a.analysis?.model_calls?.length??0),0),0),target_tool_called:generations.filter(r=>r.generation.analysis?.target_tool_called).length,target_evidence_received:generations.filter(r=>r.generation.analysis?.target_evidence_received).length,real_generation_verified:generations.filter(r=>r.generation.analysis?.real_final_generation_verified).length,generation_states:states};};
 return {overall:counts(results,cases.length),by_type:Object.fromEntries([...new Set(cases.map(c=>c.type))].map(type=>[type,counts(results.filter(r=>byID.get(r.case_id).type===type),cases.filter(c=>c.type===type).length)])),metric_method:{hit_at_k:'first matching supporting chunk (no-answer cases: target document scope chunks); errors count as misses; not fact sufficiency',mrr:'sum(1/first expected chunk rank)/retrieval attempted cases; errors/misses=0',expected_source_passage_coverage:'all required exact source passages must appear in selected target-document content; positive cases only; not semantic sufficiency',generation:'human verdict required; execution failure and target-chain-uncovered cannot become RAG pass; no keyword grading',attempt_selection:'last attempt per stage; all attempts and earlier runs retained'}};
}
