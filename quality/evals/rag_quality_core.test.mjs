import test from 'node:test';
import assert from 'node:assert/strict';
import {coverage,retrievalEvaluation,analyzeTrace,SSECollector,generationState,checks,summarize,validReview,redact,parseObservation} from './rag_quality_core.mjs';
const c={case_id:'T1',type:'multiple_facts',expected_behavior:'answer_from_document',expected_facts:[{fact_id:'whole',support_text:'整鞋两年'},{fact_id:'laces',support_text:'鞋带三个月'}]};
const registration={document_id:'doc1',chunks:[{chunk_id:'c1',content:'整鞋两年'},{chunk_id:'c2',content:'鞋带三个月'}]};
const item=(id,content,document_id='doc1')=>({chunk_id:id,content,document_id});
test('all required passages and target provenance are necessary; source/chunk hit alone is insufficient',()=>{
 const result=retrievalEvaluation(c,{items:[item('c1','整鞋两年'),item('other','鞋带三个月','otherdoc')]},registration);
 assert.equal(result.hit,true);assert.equal(result.all_required_passages_covered,false);assert.equal(result.facts[1].covered,false);
 assert.equal(coverage(c,[item('c1','整鞋两年'),item('c2','鞋带三个月')],registration).all_required_passages_covered,true);
 assert.equal(coverage({...c,expected_facts:[]},[],registration).all_required_passages_covered,null);
});
test('actual last model input, not tool trace alone, proves evidence reached model',()=>{
 const observation={tool:'search_knowledge',result:{items:[item('c1','整鞋两年'),item('c2','鞋带三个月')]}};
 const tool={stage:'tools',event_type:'search_knowledge',status:'ok',metadata_json:{result:observation.result}};
 const model={stage:'react.step.2',event_type:'llm_call',status:'ok',model:'test',metadata_json:{messages:[{role:'user',content:'问题'}],final_found:true}};
 let a=analyzeTrace([tool,model],c,registration);assert.equal(a.target_tool_called,true);assert.equal(a.target_evidence_received,false);
 model.metadata_json.messages.push({role:'user',content:'Observation:\n'+JSON.stringify(observation)+'\n\n继续'});
 a=analyzeTrace([tool,model],c,registration);assert.equal(a.final_model_evidence.all_required_passages_covered,true);assert.equal(a.real_final_generation_verified,true);
 assert.equal(parseObservation('Observation:\n{"tool":"search_knowledge","x":"}\\\"{"}\n继续').tool,'search_knowledge');
});
test('SSE preserves run id and partial answer on read interruption, CRLF and multi data lines',()=>{
 const s=new SSECollector();s.push('data: {"type":"message_start","run_id":"r1"}\r\n\r\nda');s.push('ta: {"type":"text_delta",\ndata: "delta":"部分回答"}\n\n');s.finish();
 assert.equal(s.run_id,'r1');assert.equal(s.answer,'部分回答');assert.deepEqual(s.errors,['sse_missing_message_end']);
 const failed=new SSECollector();failed.push('data: {"type":"error","code":"db_failed"}\n\ndata: {"type":"message_end"}\n\n');failed.finish();assert.deepEqual(failed.errors,['db_failed']);
});
test('no tool coverage or fallback cannot become pass; keyword-containing answer stays pending',()=>{
 const analysis={real_final_generation_verified:true,target_tool_called:true,target_evidence_received:true};const r={generation:{status:'completed',answer:'两年，三个月',analysis}};
 assert.equal(generationState(r,null,c),'pending_review');
 const review={status:'pass',reviewer:'human',reviewed_at:'2026-10-29T00:00:00Z',notes:'逐项核对',evidence_references:['trace:c1/c2'],checks:Object.fromEntries(checks.map(k=>[k,true]))};
 assert.equal(generationState(r,review,c),'passed');analysis.target_tool_called=false;assert.equal(generationState(r,review,c),'uncovered');analysis.real_final_generation_verified=false;assert.equal(generationState(r,review,c),'failed_execution');
 assert.equal(validReview({...review,notes:''},c).valid,false);
 assert.equal(validReview({...review,checks:{...review.checks,conditions_negations_exceptions:false}},c).valid,false);
});
test('metrics expose explicit denominators; no-answer is excluded from factual coverage',()=>{
 const no={...c,case_id:'N1',type:'no_answer',expected_behavior:'abstain_within_document',expected_facts:[]};
 const results=[{case_id:'T1',retrieval:{status:'completed',response:{execution_status:'ok'},evaluation:{hit:true,reciprocal_rank:1,all_required_passages_covered:false}},generation:{status:'not_run'}},{case_id:'N1',retrieval:{status:'error',evaluation:{hit:false,reciprocal_rank:0}},generation:{status:'not_run'}}];
 const s=summarize(results,[c,no],[]).overall;assert.deepEqual(s.hit_at_k,{numerator:1,denominator:2});assert.equal(s.expected_source_passage_coverage.denominator,1);assert.equal(s.retrieval_error,1);assert.equal(s.generation_states.not_run,2);
});
test('credential material is redacted without changing source evidence',()=>{
 const value=redact({token:'abc',content:'整鞋保修两年',error:'Bearer abc sk-abcdefghijklmnop'});assert.equal(value.token,'[REDACTED]');assert.equal(value.content,'整鞋保修两年');assert.ok(!value.error.includes('abcdefghijklmnop'));
});

test('unattempted selected cases stay in selected denominator; failed model call is not evidence delivery',()=>{
 const s=summarize([], [c], []).overall;assert.equal(s.selected_cases,1);assert.equal(s.retrieval_attempted,0);assert.equal(s.generation_states.not_run,1);
 const event={stage:'react.step.2',event_type:'llm_call',status:'failed',metadata_json:{messages:[{role:'user',content:'Observation:\n'+JSON.stringify({tool:'search_knowledge',result:{items:[item('c1','整鞋两年')]}})}]}};
 const a=analyzeTrace([event],c,registration);assert.equal(a.target_evidence_received,false);assert.equal(a.real_final_generation_verified,false);
});

test('answer review and target-chain coverage remain separate axes',()=>{
 const review={case_id:'T1',status:'fail',reviewer:'human',reviewed_at:'2026-10-29T00:00:00Z',notes:'未回答资料已有事实',evidence_references:['trace:no tool'],checks:Object.fromEntries(checks.map(k=>[k,false]))};
 const r={case_id:'T1',attempts:[],generation:{status:'completed',analysis:{real_final_generation_verified:true,target_tool_called:false,target_evidence_received:false}}};
 const s=summarize([r],[c],[review]).overall;assert.equal(s.generation_states.uncovered,1);assert.equal(s.generation_states.passed,0);assert.equal(s.answer_review_counts.fail,1);
});

test('new generation summary prevents fallback or partial from being real generation; legacy stays unrecorded',()=>{
 const c={expected_facts:[]};const registration={document_id:'doc'};
 for(const status of ['fallback','partial','error']){
  const events=[{stage:'react.step.1',event_type:'llm_call',status:'ok',metadata_json:JSON.stringify({raw_output:'<final>看起来正常</final>',messages:[]})},{stage:'generation',event_type:'summary',metadata_json:JSON.stringify({generation:{generation_status:status,fallback_used:status==='fallback'}})}];
  const result=analyzeTrace(events,c,registration);assert.equal(result.real_final_generation_verified,false);assert.equal(result.generation_summary.generation_status,status);
 }
 assert.equal(analyzeTrace([],c,registration).generation_summary,null);
});
