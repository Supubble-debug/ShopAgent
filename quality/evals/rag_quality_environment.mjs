// Local build/config evidence only. No model/config/prompt writes.
import { readFile,writeFile,mkdir,readdir } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');const work=path.join(root,'.local/run/rag-quality');
let phase='start';
const hash=value=>createHash('sha256').update(value).digest('hex');
async function sources(){const files=[];async function walk(dir){for(const entry of await readdir(path.join(root,dir),{withFileTypes:true})){const name=path.join(dir,entry.name);if(entry.isDirectory())await walk(name);else if(name.endsWith('.go')&&!name.endsWith('_test.go'))files.push(name);}}await walk('backend/src');await walk('backend/cmd/api');files.push('backend/go.mod','backend/go.sum');const hashes={};for(const file of files.sort())hashes[file]=hash(await readFile(path.join(root,file)));return hashes;}
async function snapshot(){
 const config={};for(const dataId of ['app','rag','infra','prompt']){
  phase='nacos_'+dataId;const response=await fetch('http://127.0.0.1:8848/nacos/v1/cs/configs?dataId=xzxg-shop-'+dataId+'-config.json&group=XZXG_SHOP',{signal:AbortSignal.timeout(5000)});if(response.status===404&&dataId==='prompt')continue;if(!response.ok)throw Error('local_nacos_read_failed');
  const data=await response.json();for(const c of data.configs??[])if(!c.is_secret&&(/^(ai\.(enabled|active_provider|model\.|small_model|large_model)|retrieval\.|vector\.enabled)/.test(c.config_key)||/^ai\.(qwen|doubao)\.(small_model|large_model)$/.test(c.config_key)))config[c.config_key]=c.config_value;
 }
 phase='mysql_prompt_hashes';const mysql=path.join(root,'.local/tools/mysql/bin/mysql');
 const lines=execFileSync(mysql,['--defaults-extra-file='+path.join(root,'.local/mysql-client.cnf'),'--protocol=SOCKET','--socket='+path.join(root,'.local/run/mysql.sock'),'--batch','--skip-column-names','xzxg_shop'],{input:'SELECT prompt_key,version,SHA2(content,256) FROM agent_prompts ORDER BY prompt_key,version;',encoding:'utf8',stdio:['pipe','pipe','pipe']}).trim().split('\n');
 const prompts=Object.fromEntries(lines.filter(Boolean).map(line=>{const [key,version,sha]=line.split('\t');return [key+':'+version,sha];}));
 phase='running_program';const pid=(await readFile(path.join(root,'.local/run/api.pid'),'utf8')).trim();if(!/^\d+$/.test(pid))throw Error('invalid_api_pid');
 const comm=execFileSync('/bin/ps',['-p',pid,'-o','comm='],{encoding:'utf8',stdio:['ignore','pipe','pipe']}).trim();if(comm!==path.join(root,'.local/tools/shopagent-api'))throw Error('unexpected_running_program');
 return {recorded_at:new Date().toISOString(),config,prompts,api_pid:pid,program:comm,binary_sha256:hash(await readFile(comm)),source_files:await sources()};
}
try{
 await mkdir(work,{recursive:true});const current=await snapshot();
 if(process.argv[2]==='before'){await writeFile(path.join(work,'environment-before.json'),JSON.stringify(current,null,2)+'\n',{mode:0o600});console.log('Saved non-sensitive pre-build configuration and Prompt hashes.');}
 else if(process.argv[2]==='record-build'){
  const previous=JSON.parse(await readFile(path.join(work,'environment-before.json'),'utf8'));
  const allowedPromptKeys=(process.env.RAG_ALLOWED_PROMPT_KEYS??'').split(',').filter(Boolean);if(allowedPromptKeys.some(k=>!['agent.prompt.route','agent.prompt.guide_intent','agent.prompt.final_output_rules'].includes(k)))throw Error('invalid_prompt_change_scope');
  const changedConfig=Object.keys(previous.config).filter(key=>current.config[key]!==previous.config[key]);const changedPrompts=Object.keys({...previous.prompts,...current.prompts}).filter(key=>current.prompts[key]!==previous.prompts[key]);const unexpectedPrompts=changedPrompts.filter(key=>!allowedPromptKeys.includes(key.slice(0,key.lastIndexOf(':'))));
  if(changedConfig.length||unexpectedPrompts.length)throw Error('existing_configuration_or_prompt_changed');
  const proof={...current,previous_api_pid:previous.api_pid,pid_restarted:previous.api_pid!==current.api_pid,existing_configuration_unchanged:true,existing_prompts_unchanged:changedPrompts.length===0,allowed_prompt_changes:changedPrompts,added_default_config_keys:Object.keys(current.config).filter(key=>!(key in previous.config)),build_method:'bash scripts/dev.sh build; stop; start; no eval strategy edits'};
  if(!proof.pid_restarted)throw Error('backend_restart_not_verified');
  await writeFile(path.join(work,'build-proof.json'),JSON.stringify(proof,null,2)+'\n',{mode:0o600});console.log(JSON.stringify({api_pid:proof.api_pid,existing_configuration_unchanged:true,existing_prompts_unchanged:changedPrompts.length===0,allowed_prompt_changes:changedPrompts,added_default_config_keys:proof.added_default_config_keys},null,2));
 }else throw Error('usage: before | record-build');
}catch(error){console.error((['existing_configuration_or_prompt_changed','unexpected_running_program','backend_restart_not_verified'].includes(error.message)?error.message:'local_environment_verification_failed')+' stage='+phase+' code='+(error.code??error.cause?.code??'unavailable')+' (no credentials printed)');process.exitCode=1;}
