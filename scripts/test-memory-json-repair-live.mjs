// Explicit acceptance: paid configured models; only a new synthetic account/session.
// Never changes prompts, model configuration, memory windows, catalog or commerce data.
import {randomUUID} from 'node:crypto';
import {mkdir,writeFile} from 'node:fs/promises';
import {resolve} from 'node:path';
import assert from 'node:assert/strict';
const base=(process.env.API_BASE_URL??'http://127.0.0.1:8080/api/v1').replace(/\/$/,'');
const out=resolve(process.env.MEMORY_REPAIR_REPORT_DIR??'docs/validation/memory-json-repair/live');
await mkdir(out,{recursive:true});
let token='';
async function request(path,{method='GET',body,raw=false}={}){
 const res=await fetch(base+path,{method,headers:{...(token?{Authorization:`Bearer ${token}`} :{}),...(body?{'Content-Type':'application/json'}:{})},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(150000)});
 if(!res.ok)throw Error(`${method} ${path}: HTTP ${res.status}`);
 return raw?res:res.json();
}
const report={kind:'real_provider_isolated_account_and_session',started_at:new Date().toISOString(),turns:[]};
try{
 const user=await request('/auth/register',{method:'POST',body:{username:`memjson_${Date.now()}`,password:randomUUID(),display_name:'记忆JSON纠正隔离验收'}});
 token=user.token; report.account_id=user.account.account_id;
 const session=await request('/agent/sessions',{method:'POST',body:{title:'记忆JSON纠正：首条+4轮无关+回忆'}});report.session_id=session.session_id;
 const queries=['清单代号松果4729，帐篷预算1370元。请记住这两点，暂时不要推荐商品。','只回答一道算术题：七加八等于几？','汉字“一”有几笔？只回答笔画数。','英文单词 cat 的中文意思是什么？','一周有几天？只回答天数。','请回忆本会话第一条消息：我的清单代号是什么，帐篷预算是多少元？'];
 for(let i=0;i<queries.length;i++){
  const start=Date.now(); const response=await request(`/agent/sessions/${session.session_id}/messages:stream`,{method:'POST',body:{content:queries[i],client_message_id:randomUUID()},raw:true});const raw=await response.text();
  const events=raw.replaceAll('\r\n','\n').split('\n\n').flatMap(frame=>{const d=frame.split('\n').filter(x=>x.startsWith('data:')).map(x=>x.slice(5).trimStart()).join('\n');return d?[JSON.parse(d)]:[]});
  const runId=events.find(x=>x.run_id)?.run_id;assert.ok(runId,'missing run ID');
  const end=events.findLast(x=>x.type==='message_end'); const answer=events.filter(x=>x.type==='text_delta').map(x=>x.delta??'').join('')||end?.text||'';
  const trace=await request(`/agent/runs/${runId}/trace`);await writeFile(resolve(out,`turn-${i+1}-trace.json`),JSON.stringify(trace,null,2)+'\n');await writeFile(resolve(out,`turn-${i+1}-events.json`),JSON.stringify(events,null,2)+'\n');
  const row={turn:i+1,query:queries[i],run_id:runId,answer,run_status:end?.run_status,generation:end?.generation,duration_ms:Date.now()-start};report.turns.push(row);await writeFile(resolve(out,'report.json'),JSON.stringify(report,null,2)+'\n');
  console.log(JSON.stringify({turn:row.turn,run_id:runId,status:row.run_status,answer}));assert.ok(end,'missing terminal event');assert.equal(end.run_status,'completed');
 }
 const last=report.turns.at(-1);const trace=await request(`/agent/runs/${last.run_id}/trace`);const rows=trace.items??[];
 // Metadata is already sanitized by the service. Decode both persisted representations.
 const metadata=row=>typeof row.metadata_json==='string'?JSON.parse(row.metadata_json):row.metadata??{};
 const selected=rows.find(x=>x.event_type==='selection_validated');assert.ok(selected,'no selection validation trace');const selection=metadata(selected);
 assert.equal(selection.candidate_count,5);assert.ok(selection.used_record_ids.includes(report.turns[0].run_id),'first source not selected');
 assert.ok(rows.some(x=>x.event_type==='applied'),'no memory applied trace');
 const answerTrace=rows.find(x=>x.stage==='react.step.1');assert.ok(answerTrace,'no answer call trace');const answerPayload=JSON.stringify(metadata(answerTrace));
 assert.ok(answerPayload.includes('清单代号松果4729，帐篷预算1370元'),'answer model did not receive original user history');assert.ok(answerPayload.includes(report.turns[0].run_id),'answer model missing source run');
 assert.ok(last.answer.includes('松果4729')&&last.answer.includes('1370'),'answer did not recall both facts');
 report.checks={candidate_count:5,first_record_selected:true,original_history_in_answer_call:true,answer_contains_both_facts:true,json_repaired:selection.json_repaired,repair_calls:rows.filter(x=>x.stage==='memory.retrieval.json_repair').length};report.passed=true;
}catch(err){report.passed=false;report.error=err.message;process.exitCode=1;console.error(err.message)}finally{report.finished_at=new Date().toISOString();await writeFile(resolve(out,'report.json'),JSON.stringify(report,null,2)+'\n');if(token)await request('/auth/logout',{method:'POST',body:{}}).catch(()=>{});console.log(JSON.stringify({passed:report.passed,session_id:report.session_id,checks:report.checks,report:resolve(out,'report.json')}));}
