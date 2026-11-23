import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,readFile,writeFile,mkdir,rm} from 'node:fs/promises';
import {execFileSync} from 'node:child_process';
import os from 'node:os';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
import {checks,sha256} from './rag_quality_core.mjs';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');
test('report recompute uses stored standards, preserves raw attempts, never contacts model/API',async()=>{
 const dir=await mkdtemp(path.join(os.tmpdir(),'rag-quality-report-test-'));
 try{
  const standard=JSON.parse((await readFile(path.join(root,'quality/data/eval/rag_quality_v1/cases.jsonl'),'utf8')).split('\n')[0]);
  // Deliberately use a snapshot-only ID: report cannot substitute current gold rows.
  standard.case_id='SNAPSHOT_TEST_ONLY';
  const source=JSON.parse(await readFile(path.join(root,'quality/data/eval/rag_quality_v1/documents.json'),'utf8'))[0];
  const run={case_ids:[standard.case_id],e2e:true,errors:[],results:[{case_id:standard.case_id,type:standard.type,standard,source_document:source,attempts:[],retrieval:{status:'completed',response:{execution_status:'ok',items:[]},evaluation:{hit:true,reciprocal_rank:1,all_required_passages_covered:true}},generation:{status:'completed',answer:'test fixture only',analysis:{real_final_generation_verified:true,target_tool_called:true,target_evidence_received:true,final_model_evidence:{all_required_passages_covered:true}}}}]};
  const review={case_id:standard.case_id,status:'pass',reviewer:'TEST_FIXTURE_NOT_A_REAL_HUMAN_REVIEW',reviewed_at:'2026-10-29T00:00:00Z',checks:Object.fromEntries(checks.map(k=>[k,true])),notes:'isolated report regression fixture, never part of live baseline',evidence_references:['test:fixture']};
  await mkdir(path.join(dir,'cases'));await writeFile(path.join(dir,'run.json'),JSON.stringify(run));await writeFile(path.join(dir,'reviews.json'),JSON.stringify([review]));await writeFile(path.join(dir,'attempts.jsonl'),'TEST_FIXTURE_ONLY\n');
  const raw=await readFile(path.join(dir,'run.json'));const attempts=await readFile(path.join(dir,'attempts.jsonl'));
  const render=()=>execFileSync(process.execPath,[path.join(root,'quality/evals/run_rag_quality.mjs'),'report','--run',dir],{cwd:root,env:{...process.env,API_BASE_URL:'http://127.0.0.1:1/api/v1'},stdio:['ignore','pipe','pipe']});
  render();let summary=JSON.parse(await readFile(path.join(dir,'summary.json'),'utf8'));assert.equal(summary.overall.generation_states.passed,1);assert.equal(summary.overall.selected_cases,1);
  review.notes='';await writeFile(path.join(dir,'reviews.json'),JSON.stringify([review]));render();summary=JSON.parse(await readFile(path.join(dir,'summary.json'),'utf8'));assert.equal(summary.overall.generation_states.pending_review,1);assert.equal(summary.invalid_reviews[0].case_id,standard.case_id);
  assert.equal(sha256(await readFile(path.join(dir,'run.json'))),sha256(raw));assert.equal(sha256(await readFile(path.join(dir,'attempts.jsonl'))),sha256(attempts));
 }finally{await rm(dir,{recursive:true,force:true});}
});
