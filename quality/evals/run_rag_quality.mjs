#!/usr/bin/env node
// Small local baseline: retrieval by default, paid Agent SSE only with --e2e.
import { readFile,writeFile,mkdir,appendFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { baseURL,authHeaders,loadJSONL } from './lib.mjs';
import { sha256,redact,validateSources,retrievalEvaluation,analyzeTrace,SSECollector,checks,generationState,validReview,diagnoses,summarize } from './rag_quality_core.mjs';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');
const datasetRoot=path.join(root,'quality/data/eval/rag_quality_v1');
const registryPath=path.join(root,'.local/run/rag-quality/registry.json');
const base=baseURL.replace(/\/$/,'');
const args=process.argv.slice(2);const mode=args[0]?.startsWith('--')?'run':args.shift()??'run';
const values={};const flags=new Set(['--e2e','--apply']);
for(let i=0;i<args.length;i++){const key=args[i];if(flags.has(key)){values[key]=true;continue;}if(!['--case','--limit','--retries','--run','--out-root','--condition'].includes(key)||!args[i+1]||args[i+1].startsWith('--'))throw Error('invalid_argument:'+key);values[key]=args[++i];}
const json=async file=>JSON.parse(await readFile(file,'utf8'));
async function save(file,value){await writeFile(file,JSON.stringify(redact(value),null,2)+'\n',{mode:0o600});}
const docs=await json(path.join(datasetRoot,'documents.json'));const verified=await json(path.join(datasetRoot,'verified.json'));const cases=await loadJSONL(path.join(datasetRoot,'cases.jsonl'));validateSources(docs,verified,cases);
class HTTPError extends Error{constructor(status){super('http_'+status);this.status=status;}}
class API {
 constructor(){this.tokens={};}
 async request(endpoint,{token,method='GET',body,timeout=20000}={}){
  const response=await fetch(base+endpoint,{method,headers:{...(token?authHeaders(token):{}),...(body?{'Content-Type':'application/json'}:{})},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(timeout)});
  if(!response.ok)throw new HTTPError(response.status);return response.json();
 }
 async login(role){if(this.tokens[role])return this.tokens[role];const prefix=role==='admin'?'EVAL_ADMIN':role==='merchant'?'EVAL_MERCHANT':'EVAL';const result=await this.request('/auth/login',{method:'POST',body:{username:process.env[prefix+'_USERNAME']??role,password:process.env[prefix+'_PASSWORD']??role+'123456'}});this.tokens[role]=result.token;return result.token;}
 async close(){await Promise.allSettled(Object.values(this.tokens).map(token=>this.request('/auth/logout',{token,method:'POST',body:{}})));}
}
function safeError(error){const known=['registry_api_mismatch','run_prepare_apply_first','vector_must_remain_disabled','current_phase1_contract_not_running','build_proof_binary_mismatch','build_proof_source_mismatch'];return {code:known.includes(error.message)?error.message:error instanceof HTTPError?error.message:error.name==='TimeoutError'?'request_timeout':error.name==='AbortError'?'request_aborted':'request_or_processing_failed',http_status:error.status??null};}
function assertLocal(){const url=new URL(base);if(!['127.0.0.1','localhost','[::1]'].includes(url.hostname)||url.username||url.password||url.search||url.hash)throw Error('local_api_required');if(url.port==='18080')throw Error('old_demo_is_not_current_baseline');}
async function preflight(api){
 assertLocal();const admin=await api.login('admin');const health=await api.request('/health');
 const configItems=[];for(let page=1;page<=10;page++){const data=await api.request('/admin/configs?page='+page+'&page_size=100',{token:admin});configItems.push(...(data.items??[]));if(page*(data.page_size??100)>=(data.total??configItems.length))break;}
 const config=Object.fromEntries(configItems.filter(c=>!c.is_secret&&(/^(ai\.(enabled|active_provider|model\.|small_model|large_model)|retrieval\.|vector\.enabled)/.test(c.config_key)||/^ai\.(qwen|doubao)\.(small_model|large_model)$/.test(c.config_key))).map(c=>[c.config_key,c.config_value]));
 const keyConfigured=configItems.some(c=>c.is_secret&&c.config_key==='ai.'+(config['ai.active_provider']??'qwen')+'.api_key'&&!!c.config_value);
 if(config['vector.enabled']!=='false')throw Error('vector_must_remain_disabled');
 const probe=await api.request('/eval/rag',{token:admin,method:'POST',body:{query:'zqvxnmkj9837246501',top_k:3}});
 if(!probe.execution_status||!Array.isArray(probe.items)||probe.channels?.vector?.status!=='disabled')throw Error('current_phase1_contract_not_running');
 const build=await json(path.join(root,'.local/run/rag-quality/build-proof.json'));const binary=await readFile(path.join(root,'.local/tools/shopagent-api'));if(sha256(binary)!==build.binary_sha256)throw Error('build_proof_binary_mismatch');for(const [file,hash]of Object.entries(build.source_files)){if(sha256(await readFile(path.join(root,file)))!==hash)throw Error('build_proof_source_mismatch');}
 return {health,config,key_configured:keyConfigured,real_model_enabled:config['ai.enabled']!=='false'&&keyConfigured,contract_probe:probe,build_proof:build,api_base:base};
}
async function prepare(){
 const plan=docs.map(d=>({document_key:d.document_key,title:d.title,content_sha256:d.content_sha256,chunks:verified.documents.find(v=>v.document_key===d.document_key).chunks.length}));
 if(!values['--apply']){console.log(JSON.stringify({dry_run:true,documents:plan},null,2));return;}
 const api=new API();try{
  await preflight(api);const token=await api.login('merchant');let registry={api_base:base,documents:{},created_history:[]};try{registry=await json(registryPath);}catch(error){if(error.code!=='ENOENT')throw error;}
  if(registry.api_base!==base)throw Error('registry_api_mismatch');await mkdir(path.dirname(registryPath),{recursive:true});
  const existing=[];for(let page=1;page<50;page++){const data=await api.request('/merchant/documents?page='+page+'&page_size=100',{token});existing.push(...data.items);if(page*(data.page_size??100)>=data.total)break;}
  for(const d of docs){
   const old=registry.documents[d.document_key];let document=old&&existing.find(x=>x.document_id===old.document_id);
   if(!document)document=existing.find(x=>x.title===d.title&&x.content_hash===d.content_sha256);
   let owned=old?.created_by_this_suite??false;
   if(!document){document=await api.request('/merchant/documents',{token,method:'POST',body:{title:d.title,doc_type:d.doc_type,content:d.content,content_hash:d.content_sha256}});owned=!existing.some(x=>x.document_id===document.document_id);if(owned)registry.created_history.push({document_key:d.document_key,document_id:document.document_id,content_sha256:d.content_sha256,created_at:new Date().toISOString()});}
   if(document.title!==d.title||document.content_hash!==d.content_sha256)throw Error('upload_dedup_source_mismatch');
   // Persist ownership immediately, even if the following verification fails.
   registry.documents[d.document_key]={document_id:document.document_id,title:d.title,content_sha256:d.content_sha256,created_by_this_suite:owned,chunks:[]};await save(registryPath,registry);
   const retrieval=await api.request('/eval/rag',{token:await api.login('admin'),method:'POST',body:{query:d.title,top_k:20}});
   const selected=retrieval.items.filter(i=>i.document_id===document.document_id);
   const expected=verified.documents.find(v=>v.document_key===d.document_key).chunks;
   for(const c of expected){const found=selected.find(i=>i.chunk_index===c.chunk_index);if(!found||found.truncated||found.content!==c.content)throw Error('uploaded_chunks_not_verified:'+d.document_key);}
   registry.documents[d.document_key].chunks=selected.map(i=>({chunk_id:i.chunkId,chunk_index:i.chunk_index,content:i.content}));registry.documents[d.document_key].verified_at=new Date().toISOString();await save(registryPath,registry);console.log('verified upload '+d.document_key+' '+document.document_id);
  }
  console.log('Registry: '+registryPath);
 }finally{await api.close();}
}
function selectedCases(){let selected=cases;const ids=values['--case']?.split(',');if(ids){if(ids.some(id=>!cases.some(c=>c.case_id===id)))throw Error('unknown_case_id');selected=selected.filter(c=>ids.includes(c.case_id));}if(values['--limit']){const n=Number(values['--limit']);if(!Number.isInteger(n)||n<1||n>cases.length)throw Error('invalid_limit');selected=selected.slice(0,n);}return selected;}
async function generate(api,c,registration,dir,journal,checkpoint){
 const token=await api.login('user');const output=new SSECollector();let session;let streamFailure=null;
 try{
  session=await api.request('/agent/sessions',{token,method:'POST',body:{title:'RAGQ-'+c.case_id+'-'+path.basename(dir)}});
  await checkpoint({status:'started',session_id:session.session_id,run_id:null});
  const response=await fetch(base+'/agent/sessions/'+session.session_id+'/messages:stream',{method:'POST',headers:{...authHeaders(token),'Content-Type':'application/json',Accept:'text/event-stream'},body:JSON.stringify({content:c.question,client_message_id:'ragq_'+randomUUID()}),signal:AbortSignal.timeout(240000)});
  if(!response.ok)throw new HTTPError(response.status);if(!response.body)throw Error('missing_stream_body');const decoder=new TextDecoder();let recordedRun=false;let lastSave=0;
  for await(const bytes of response.body){output.push(decoder.decode(bytes,{stream:true}));if(output.run_id&&!recordedRun){recordedRun=true;await journal({event:'message_start',session_id:session.session_id,run_id:output.run_id});}if(Date.now()-lastSave>1000){lastSave=Date.now();await save(path.join(dir,'sse-partial.json'),output);}}
  output.push(decoder.decode());
 }catch(error){streamFailure=safeError(error);}finally{output.finish();await save(path.join(dir,'sse.json'),output);}
 let trace=[];let traceFailure=null;
 if(output.run_id){for(let i=0;i<3;i++){
  try{const response=await api.request('/admin/agent/runs/'+output.run_id+'/trace',{token:await api.login('admin')});trace=response.items??[];await journal({event:'trace_read',attempt:i+1,event_count:trace.length});if(trace.length)break;}catch(error){traceFailure=safeError(error);await journal({event:'trace_read_error',attempt:i+1,error:traceFailure});}if(i<2)await new Promise(r=>setTimeout(r,300));
 }}
 await save(path.join(dir,'trace.json'),{items:trace});const analysis=analyzeTrace(trace,c,registration);
 return {status:streamFailure||output.errors.length||!output.run_id||!trace.length?'error':'completed',session_id:session?.session_id??null,run_id:output.run_id||null,trace_id:output.trace_id||null,answer:output.answer,stream_ended:output.ended,stream_errors:output.errors,error:streamFailure,trace_error:traceFailure,analysis,files:{sse:path.relative(root,path.join(dir,'sse.json')),trace:path.relative(root,path.join(dir,'trace.json'))}};
}
async function run(){
 const selected=selectedCases();const retries=Number(values['--retries']??0);if(!Number.isInteger(retries)||retries<0||retries>2)throw Error('retries_must_be_0_to_2');
 const directory=path.join(path.resolve(values['--out-root']??path.join(root,'outputs/RAG小规模质量评测')),'run_'+new Date().toISOString().replace(/[-:.]/g,'')+'_'+randomUUID().slice(0,8));await mkdir(directory,{recursive:true});await mkdir(path.join(directory,'cases'));await mkdir(path.join(directory,'attempts'));
 const experiment=values['--condition']?await json(path.resolve(values['--condition'])):null;
 const manifest={experiment_condition:experiment,type:'rag_quality_baseline',started_at:new Date().toISOString(),api_base:base,case_ids:selected.map(c=>c.case_id),e2e:!!values['--e2e'],case_standards:selected,retries,top_k:3,source_hashes:Object.fromEntries(docs.map(d=>[d.document_key,d.content_sha256])),standards_sha256:sha256(await readFile(path.join(datasetRoot,'cases.jsonl'))),results:[],preflight:null,errors:[]};
 const reviews=selected.map(c=>({case_id:c.case_id,status:'pending_review',reviewer:'',reviewed_at:null,checks:Object.fromEntries(checks.map(key=>[key,null])),notes:'',evidence_references:[]}));await save(path.join(directory,'reviews.json'),reviews);
 const journal=async record=>appendFile(path.join(directory,'attempts.jsonl'),JSON.stringify(redact({at:new Date().toISOString(),...record}))+'\n',{mode:0o600});
 const api=new API();let registry;
 try{
  registry=await json(registryPath);if(registry.api_base!==base)throw Error('registry_api_mismatch');for(const c of selected){const d=registry.documents[c.target_document_key];if(!d?.chunks.length||d.content_sha256!==c.target_content_sha256)throw Error('run_prepare_apply_first');}
  manifest.preflight=await preflight(api);await save(path.join(directory,'run.json'),manifest);
  for(const [index,c] of selected.entries()){
   const registration=registry.documents[c.target_document_key];const result={case_id:c.case_id,type:c.type,standard:c,source_document:docs.find(d=>d.document_key===c.target_document_key),registration,attempts:[],retrieval:{status:'not_run'},generation:{status:'not_run',reason:values['--e2e']?'not_started':'retrieval_only_default'}};
   manifest.results.push(result);
   const checkpoint=async()=>{await save(path.join(directory,'cases',c.case_id+'.json'),result);await save(path.join(directory,'run.json'),manifest);};await checkpoint();
   for(let attempt=1;attempt<=1+retries;attempt++){
    const id=c.case_id+'_retrieval_'+attempt;await journal({event:'attempt_started',case_id:c.case_id,stage:'retrieval',attempt});
    let ret;try{const response=await api.request('/eval/rag',{token:await api.login('admin'),method:'POST',body:{query:c.question,top_k:3}});if(!response.execution_status||!Array.isArray(response.items))throw Error('missing_retrieval_contract');ret={status:response.execution_status==='error'?'error':'completed',response,evaluation:retrievalEvaluation(c,response,registration)};}catch(error){ret={status:'error',error:safeError(error),evaluation:retrievalEvaluation(c,{items:[]},registration)};}
    result.retrieval=ret;result.attempts.push({stage:'retrieval',attempt,...ret});await save(path.join(directory,'attempts',id+'.json'),ret);await journal({event:'attempt_completed',case_id:c.case_id,stage:'retrieval',attempt,status:ret.status,execution_status:ret.response?.execution_status});await checkpoint();if(ret.status!=='error')break;
   }
   console.log(`${index+1}/${selected.length} ${c.case_id} retrieval=${result.retrieval.response?.execution_status??'error'} passages=${result.retrieval.evaluation?.all_required_passages_covered??'n/a'}`);
   if(values['--e2e']&&manifest.preflight.real_model_enabled){
    for(let attempt=1;attempt<=1+retries;attempt++){
     const dir=path.join(directory,'attempts',c.case_id+'_generation_'+attempt);await mkdir(dir);await journal({event:'attempt_started',case_id:c.case_id,stage:'generation',attempt});
     let gen;try{gen=await generate(api,c,registration,dir,record=>journal({case_id:c.case_id,stage:'generation',attempt,...record}),async partial=>{result.generation=partial;await checkpoint();});}catch(error){gen={status:'error',error:safeError(error)};}
     result.generation=gen;result.attempts.push({stage:'generation',attempt,...gen});await save(path.join(dir,'result.json'),gen);await journal({event:'attempt_completed',case_id:c.case_id,stage:'generation',attempt,status:gen.status,run_id:gen.run_id,real_final_generation:gen.analysis?.real_final_generation_verified??false});await checkpoint();console.log(`${c.case_id} generation=${gen.status} target_tool=${gen.analysis?.target_tool_called??false} real_final=${gen.analysis?.real_final_generation_verified??false}`);if(gen.status==='completed'&&gen.analysis?.real_final_generation_verified)break;
    }
   }else if(values['--e2e']){result.generation={status:'not_run',reason:'real_model_disabled_or_key_missing'};await checkpoint();}
   await new Promise(r=>setTimeout(r,300));
  }
 }catch(error){manifest.errors.push({stage:'setup_or_preflight',...safeError(error),detail:['registry_api_mismatch','run_prepare_apply_first','vector_must_remain_disabled','current_phase1_contract_not_running'].includes(error.message)?error.message:'setup_or_preflight_failed'});await journal({event:'setup_failed',error:manifest.errors.at(-1)});}
 finally{manifest.finished_at=new Date().toISOString();await save(path.join(directory,'run.json'),manifest);await api.close();await render(directory);console.log('REPORT '+directory);if(manifest.errors.length||manifest.results.some(r=>r.retrieval.status==='error'||(values['--e2e']&&(r.generation.status==='error'||r.generation.status==='not_run'||!r.generation.analysis?.real_final_generation_verified))))process.exitCode=1;}
}
function ratio(metric){return `${metric.numerator}/${metric.denominator}`;}
function code(value){return '```json\n'+JSON.stringify(redact(value),null,2)+'\n```';}
async function render(directory){
 const run=await json(path.join(directory,'run.json'));const reviews=await json(path.join(directory,'reviews.json'));const selected=run.case_ids.map(id=>run.results.find(r=>r.case_id===id)?.standard??run.case_standards?.find(c=>c.case_id===id)??cases.find(c=>c.case_id===id));const summary=summarize(run.results,selected,reviews);const reviewByID=new Map(reviews.map(r=>[r.case_id,r]));
 const rows=[];const invalid=[];
 for(const result of run.results){const c=result.standard;const review=reviewByID.get(c.case_id);const validation=validReview(review,c);if(review?.status!=='pending_review'&&!validation.valid)invalid.push({case_id:c.case_id,reason:validation.reason});const state=generationState(result,review,c);const causes=diagnoses(result,review,c);
  rows.push(`| [${c.case_id}](cases/${c.case_id}.md) | ${c.type} | ${result.retrieval.response?.execution_status??'error'} | ${result.retrieval.evaluation?.all_required_passages_covered??'不适用'} | ${result.generation.analysis?.target_tool_called??'未运行'} | ${state} |`);
  const body=`# ${c.case_id} — ${c.type}\n\n问题：${c.question}\n\n预期行为：${c.expected_behavior}\n\n## 原文与固定标准\n\n原文和标准由实现助手离线固定编写，经过确定性核验；未经过用户人工审定，待评 Qwen 模型未参与制定。旧字段中的“人工编写”表示离线预设，不是用户已审核。\n\n资料：${result.source_document.title}\n\nSHA256：${result.source_document.content_sha256}\n\n${result.source_document.content}\n\n预期事实、对象、条件、例外与原文句段：\n\n${code(c.expected_facts)}\n\n人工标准：${c.human_rubric.join('；')}\n\n## 检索实际证据\n\n${code(result.retrieval)}\n\n## 真实 Agent 调用及模型最终输入\n\nSession：${result.generation.session_id??'未运行'}；Run：${result.generation.run_id??'未运行'}\n\n${code(result.generation.analysis??{status:result.generation.status,reason:result.generation.reason,error:result.generation.error})}\n\n## 实际回答\n\n${result.generation.answer||'（未获得回答；查看执行状态，不能当通过）'}\n\n## 人工结论与可能归因\n\n当前统计状态：${state}\n\n${code({review,validation,possible_causes:causes})}\n\n所有尝试（含错误/重试）：\n\n${code(result.attempts.map(a=>({stage:a.stage,attempt:a.attempt,status:a.status,run_id:a.run_id,error:a.error,files:a.files})))}\n`;
  await writeFile(path.join(directory,'cases',c.case_id+'.md'),body);
 }
 const enriched={...summary,selected_case_count:run.case_ids.length,actual_case_records:run.results.length,setup_errors:run.errors,invalid_reviews:invalid,attempt_count:run.results.reduce((n,r)=>n+r.attempts.length,0),report_updated_at:new Date().toISOString()};await save(path.join(directory,'summary.json'),enriched);if(invalid.length)console.warn('Invalid reviews remain pending: '+invalid.map(r=>r.case_id+':'+r.reason).join(', '));
 const overall=summary.overall;let markdown=`# 小规模 RAG 质量基线\n\n运行：${path.basename(directory)}\n\n选择 ${run.case_ids.length} 题，实际记录 ${run.results.length} 题。端到端显式启用：${run.e2e}。无自动语义裁判；未人工审核不默认通过。\n\n原文覆盖仅为“预期原文覆盖检查”，并非通用语义充分性判断。未提供答案的题不参与原文事实覆盖分母。\n\n原文/标准由实现助手离线编写，待用户复核；待评 Qwen 模型未参与原文/标准制定。\n\n## 整体\n\n${code(overall)}\n\n## 按问题类型\n\n| 类型 | 实际检索 | 正常/降级/失败 | Hit@3 | MRR（分子/分母） | 全部预期原文覆盖 | 实际生成 | 目标工具调用 | 待审核/通过/人工失败/执行失败/未覆盖/未运行 |\n|---|---:|---|---|---|---|---:|---|---|\n`;
 for(const [type,s]of Object.entries(summary.by_type)){const g=s.generation_states;markdown+=`| ${type} | ${s.retrieval_attempted}/${s.selected_cases} | ${s.retrieval_ok}/${s.retrieval_degraded}/${s.retrieval_error} | ${ratio(s.hit_at_k)} | ${s.mrr.sum.toFixed(3)}/${s.mrr.denominator} | ${ratio(s.expected_source_passage_coverage)} | ${s.generation_attempted}/${s.selected_cases} | ${s.target_tool_called}/${s.generation_attempted} | ${g.pending_review}/${g.passed}/${g.failed_manual}/${g.failed_execution}/${g.uncovered}/${g.not_run} |\n`;}
 markdown+=`\n## 每题入口\n\n| 用例 | 类型 | 检索执行 | 全部预期原文覆盖 | 目标工具调用 | 生成结论 |\n|---|---|---|---|---|---|\n${rows.join('\n')}\n\n## 分母与判断\n\n${code(summary.metric_method)}\n\nMRR 的实际值为分子除以分母；分母为 0 时不适用。HTTP/检索异常计入检索失败，Hit/MRR 计 0。原文覆盖只检查选中目标资料的正文，全部必需句段都出现才算该题覆盖；无答案题不作事实覆盖通过。生成失败包含执行失败与人工失败，分别列出。pending_review 不计为通过；没有目标工具或没有目标资料实际进入模型输入记未覆盖。\n\n每题 Markdown 保存“问题→原文→检索证据→实际模型输入→回答→判定依据”。完整 SSE/trace 在 attempts/；attempts.jsonl 记录开始、失败、读取和重试。统计使用每阶段最后一次尝试，不删除早期尝试。\n\n人工审核：编辑本目录 reviews.json 后运行 report --run 本目录。没有人工证据不能把答案中的数字关键词当通过。\n\n## 设置/审核异常\n\n${code({setup_errors:run.errors,invalid_reviews:invalid})}\n`;
 await writeFile(path.join(directory,'report.md'),markdown);
}
try{
 if(mode==='validate')console.log('20-case source/hash/standard validation passed; no API/model call');
 else if(mode==='prepare')await prepare();
 else if(mode==='run')await run();
 else if(mode==='report'){if(!values['--run'])throw Error('--run_required');await render(path.resolve(values['--run']));console.log('report recomputed; raw attempts unchanged');}
 else throw Error('usage: validate | prepare [--apply] | run [--e2e] [--case ID,ID] [--limit N] [--retries 0..2] | report --run DIR');
}catch(error){console.error(redact(error.message));process.exitCode=1;}
