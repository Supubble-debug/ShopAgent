// Runs the preserved pre-RAG binary against a dedicated local database.
// The Nacos bridge forwards GET only; startup POSTs are acknowledged locally.
import http from 'node:http';
import { spawn, execFileSync } from 'node:child_process';
import { readFile, writeFile, mkdir, open } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'..');
const work=path.join(root,'.local/run/rag-before');
const binary=path.join(root,'.local/run/rag-phase1-backup/shopagent-api-before');
const node=path.join(root,'.local/tools/node/bin/node');
const mysql=path.join(root,'.local/tools/mysql/bin/mysql');
const socket=path.join(root,'.local/run/mysql.sock');
const credentialFile=path.join(work,'database.json');
const database='xzxg_shop_rag_before_20261029';
const username='rag_before_demo_20261029';
const label='com.supubble.shopagent.rag-before';
const target=`gui/${process.getuid()}/${label}`;
const api='http://127.0.0.1:18080/api/v1';
const currentNacos='http://127.0.0.1:8848';
const group='XZXG_SHOP';
const domains=new Set(['xzxg-shop-app-config.json','xzxg-shop-rag-config.json','xzxg-shop-infra-config.json','xzxg-shop-prompt-config.json']);
function launchctl(...args){return execFileSync('/bin/launchctl',args,{encoding:'utf8',stdio:['ignore','pipe','pipe']});}
function rootSQL(sql){return execFileSync(mysql,['--defaults-extra-file='+path.join(root,'.local/mysql-client.cnf'),'--protocol=SOCKET','--socket='+socket,'--batch','--skip-column-names'],{input:sql,encoding:'utf8',stdio:['pipe','pipe','pipe']}).trim();}
async function healthy(){try{return (await fetch(api+'/health',{signal:AbortSignal.timeout(1500)})).ok;}catch{return false;}}
async function credentials(){return JSON.parse(await readFile(credentialFile,'utf8'));}
async function setup(){
 await mkdir(path.join(work,'migrations'),{recursive:true,mode:0o700});
 await readFile(binary); // Fail before changing anything if the preserved binary is missing.
 let saved;
 try{saved=await credentials();}catch(error){if(error.code!=='ENOENT')throw error;}
 if(!saved){
  const occupied=rootSQL(`SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME='${database}'; SELECT COUNT(*) FROM mysql.user WHERE User='${username}';`);
  if(occupied.split('\n').some(n=>n!=='0'))throw new Error('demo_name_already_exists_without_ownership_record');
  saved={database,username,password:randomBytes(24).toString('hex')};
  rootSQL(`CREATE DATABASE ${database} CHARACTER SET utf8mb4; CREATE USER '${username}'@'localhost' IDENTIFIED BY '${saved.password}'; GRANT ALL PRIVILEGES ON ${database}.* TO '${username}'@'localhost';`);
  await writeFile(credentialFile,JSON.stringify(saved),{mode:0o600});
 }
 if(saved.database!==database||saved.username!==username)throw new Error('unexpected_demo_ownership_record');
 const schema=execFileSync('/usr/bin/git',['show','HEAD:backend/migrations/001_mysql_schema.sql'],{cwd:root,encoding:'utf8',stdio:['ignore','pipe','pipe']});
 await writeFile(path.join(work,'migrations/001_mysql_schema.sql'),schema,{mode:0o600});
}
async function seedFixture(){
 async function req(endpoint,method='GET',body,token){
  const response=await fetch(api+endpoint,{method,headers:{...(body?{'Content-Type':'application/json'}:{}),...(token?{Authorization:'Bearer '+token}:{})},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(15000)});
  if(!response.ok)throw new Error('demo_seed_http_'+response.status);
  return response.json();
 }
 const login=await req('/auth/login','POST',{username:'merchant',password:'merchant123456'});
 try{
  const fixtures=JSON.parse(await readFile(path.join(root,'outputs/RAG第一阶段-验收资料/manifest.json'),'utf8'));
  const fixture=fixtures.find(f=>f.code==='B729');
  if(!fixture)throw new Error('missing_manual_fixture');
  const doc=await req('/merchant/documents','POST',{title:fixture.title,doc_type:fixture.doc_type,content:fixture.content},login.token);
  await writeFile(path.join(work,'fixture.json'),JSON.stringify({document_id:doc.document_id,title:fixture.title,api},null,2)+'\n',{mode:0o600});
 }finally{await req('/auth/logout','POST',{},login.token).catch(()=>{});}
}
async function serve(){
 const saved=await credentials();
 const bridge=http.createServer(async(req,res)=>{
  try{
   const url=new URL(req.url,'http://127.0.0.1:18848');
   if(url.pathname!=='/nacos/v1/cs/configs'){res.writeHead(404).end();return;}
   if(req.method==='POST'){
    // Old Seed publishes defaults; do not let it write to the user's Nacos.
    req.resume();res.writeHead(200,{'Content-Type':'text/plain'}).end('true');return;
   }
   if(req.method!=='GET'||!domains.has(url.searchParams.get('dataId'))||url.searchParams.get('group')!==group){res.writeHead(403).end();return;}
   const response=await fetch(currentNacos+url.pathname+url.search,{signal:AbortSignal.timeout(2500)});
   const text=await response.text();
   res.writeHead(response.status,{'Content-Type':response.headers.get('content-type')??'application/json'}).end(text);
  }catch{res.writeHead(503).end('configuration_unavailable');}
 });
 await new Promise((resolve,reject)=>{bridge.once('error',reject);bridge.listen(18848,'127.0.0.1',resolve);});
 const logfile=await open(path.join(work,'api.log'),'a',0o600);
 const child=spawn(binary,[],{cwd:work,env:{...process.env,
  APP_ENV:'local',API_ADDR:'127.0.0.1:18080',RUN_MIGRATIONS:'true',BOOTSTRAP_VECTOR_INDEX:'false',
  MYSQL_DSN:`${saved.username}:${saved.password}@unix(${socket})/${saved.database}?parseTime=true&loc=Local`,
  NACOS_ADDR:'http://127.0.0.1:18848',NACOS_GROUP:group,NACOS_NAMESPACE:'',NACOS_DATA_ID:'xzxg-shop-app-config.json',
  GOMEMLIMIT:'256MiB',GOMAXPROCS:'2'},stdio:['ignore',logfile.fd,logfile.fd]});
 await logfile.close();
 await writeFile(path.join(work,'api.pid'),String(child.pid)+'\n');
 let stopping=false;
 const stop=()=>{if(stopping)return;stopping=true;child.kill('SIGTERM');bridge.close();};
 process.on('SIGTERM',stop);process.on('SIGINT',stop);
 child.on('exit',code=>{bridge.close();process.exit(stopping?0:code??1);});
 child.on('error',()=>{bridge.close();process.exit(1);});
}
try{
 const mode=process.argv[2]??'status';
 if(mode==='_serve'){await serve();}
 else if(mode==='start'){
  await setup();
  let registered=false;try{launchctl('print',target);registered=true;}catch{}
  if(!registered){
   const plist=path.join(work,'launchd.plist');
   await writeFile(plist,`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>Label</key><string>${label}</string><key>ProgramArguments</key><array><string>${node}</string><string>${fileURLToPath(import.meta.url)}</string><string>_serve</string></array><key>WorkingDirectory</key><string>${root}</string><key>RunAtLoad</key><true/><key>ExitTimeOut</key><integer>30</integer><key>StandardOutPath</key><string>${work}/supervisor.log</string><key>StandardErrorPath</key><string>${work}/supervisor.log</string></dict></plist>`,{mode:0o600});
   launchctl('bootstrap',`gui/${process.getuid()}`,plist);
  }else if(!await healthy()){launchctl('kickstart',target);}
  let ready=false;
  for(let i=0;i<30;i++){if(await healthy()){ready=true;break;}await new Promise(r=>setTimeout(r,500));}
  if(!ready)throw new Error('before_demo_start_timeout');
  await seedFixture();
  console.log('改造前实例已就绪：'+api+'；独立数据库 '+database+'；资料 观澜鞋具RAG验收B729。');
 }else if(mode==='stop'){
  try{launchctl('bootout',target);}catch{if(await healthy())throw new Error('unmanaged_demo_process');}
  for(let i=0;i<30&&await healthy();i++)await new Promise(r=>setTimeout(r,500));
  if(await healthy())throw new Error('before_demo_stop_timeout');
  console.log('旧版实例已停止；新版不受影响，隔离数据保留。');
 }else if(mode==='status'){
  console.log(JSON.stringify({before_api:api,healthy:await healthy(),isolated_database:database,after_api:'http://127.0.0.1:8080/api/v1'},null,2));
 }else{console.error('用法：node scripts/rag-before-demo.mjs {start|stop|status}');process.exitCode=2;}
}catch(error){
 const safe=['demo_name_already_exists_without_ownership_record','unexpected_demo_ownership_record','before_demo_start_timeout','before_demo_stop_timeout','unmanaged_demo_process','missing_manual_fixture'].includes(error.message)?error.message:'before_demo_setup_failed';
 console.error(safe+'（未输出凭据；日志位于 .local/run/rag-before）');process.exitCode=1;
}
