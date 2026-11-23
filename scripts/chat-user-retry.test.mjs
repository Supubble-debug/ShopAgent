import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,rm,stat,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {spawn} from 'node:child_process';
import http from 'node:http';
import {once} from 'node:events';
import {MessageOutbox} from './chat-user-outbox.mjs';

async function directory(t){const path=await mkdtemp(join(tmpdir(),'shopagent-retry-'));t.after(()=>rm(path,{recursive:true,force:true}));return path;}

test('outbox persists original logical ID/payload, isolates account and creates new ID only for new message',async t=>{
 const dir=await directory(t);let box=new MessageOutbox(dir,'http://localhost:8080/api/v1','a');box.session('s');const first=box.begin('加购');
 assert.equal((await stat(box.file)).mode&0o777,0o600);
 assert.throws(()=>box.begin('加购'),/retry/);assert.throws(()=>box.newSession(),/retry/);
 assert.throws(()=>new MessageOutbox(dir,'http://127.0.0.1:8080/api/v1','a'),/已有终端/);
 box.close();box=new MessageOutbox(dir,'http://127.0.0.1:8080/api/v1','a');assert.deepEqual(box.retry(),first);
 assert.equal(box.finish('running'),false);assert.ok(box.state.pending);box.finish('completed');const next=box.begin('加购');assert.notEqual(next.client_message_id,first.client_message_id);box.close();
 const other=new MessageOutbox(dir,'http://127.0.0.1:8080/api/v1','b');assert.equal(other.state.pending,null);other.close();
});

test('corrupt outbox fails closed and never replaces old IDs',async t=>{
 const dir=await directory(t);const box=new MessageOutbox(dir,'http://127.0.0.1/api/v1','a');const file=box.file;box.close();await writeFile(file,'broken');
 assert.throws(()=>new MessageOutbox(dir,'http://127.0.0.1/api/v1','a'),/损坏/);
 await writeFile(file,JSON.stringify({version:1,api:'http://127.0.0.1/api/v1',account:'a',session_id:'s',pending:false,last:null}));
 assert.throws(()=>new MessageOutbox(dir,'http://127.0.0.1/api/v1','a'),/损坏/);
});

async function networkFixture(t){
 const dir=await directory(t),requests=[],seen=new Map();let writes=0,sessions=0;
 const server=http.createServer(async(req,res)=>{
  let raw='';for await(const c of req)raw+=c;const body=raw?JSON.parse(raw):{};res.setHeader('Content-Type','application/json');
  if(req.url.endsWith('/health')||req.url.endsWith('/auth/logout'))return res.end('{}');
  if(req.url.endsWith('/auth/login'))return res.end(JSON.stringify({token:'test',account:{account_id:'account',role:'user',display_name:'test'}}));
  if(req.url==='/api/v1/agent/sessions'){sessions++;return res.end(JSON.stringify({session_id:`stable_session_${sessions}`}));}
  if(req.url.endsWith('/messages:stream')){
   requests.push({url:req.url,body});assert.ok(body.client_message_id);
   if(!seen.has(body.client_message_id)){
    writes++;seen.set(body.client_message_id,{content:body.content,attachments:body.attachments});
    // The simulated business has committed before the response is lost.
    res.writeHead(200,{'Content-Type':'text/event-stream'});res.write('data: {"type":"message_start","run_id":"stable_run"}\n\n');res.destroy();return;
   }
   assert.deepEqual(seen.get(body.client_message_id),{content:body.content,attachments:body.attachments});
   res.setHeader('Content-Type','text/event-stream');
   for(const e of [{type:'duplicate_message',run_id:'stable_run',run_status:'completed'}, {type:'text_delta',delta:'已恢复首次结果'}, {type:'message_end',run_id:'stable_run',run_status:'completed'}])res.write(`data: ${JSON.stringify(e)}\n\n`);return res.end();
  }
  res.statusCode=404;res.end('{}');
 });server.listen(0,'127.0.0.1');await once(server,'listening');t.after(()=>server.close());
 return {requests,seedPending(){
  const box=new MessageOutbox(dir,`http://127.0.0.1:${server.address().port}/api/v1`,'account');
  box.session('pending_session');const record=box.begin('待恢复消息');box.close();return record;
 },get writes(){return writes;},get sessions(){return sessions;},async run(input){
  const child=spawn(process.execPath,['scripts/chat-user.mjs'],{cwd:new URL('..',import.meta.url),env:{...process.env,SHOP_CHAT_STATE_DIR:dir,API_BASE_URL:`http://127.0.0.1:${server.address().port}/api/v1`},stdio:['pipe','pipe','pipe']});
  let output='';child.stdout.on('data',x=>output+=x);child.stderr.on('data',x=>output+=x);child.stdin.end(input);const [code]=await once(child,'exit');assert.equal(code,0,output);return output;
 }};
}

test('lost response automatically retries the same logical ID and executes once',async t=>{
 const f=await networkFixture(t);const output=await f.run('把鼠标加入购物车\n/retry\n/exit\n');
 assert.equal(f.requests.length,2);assert.equal(f.requests[0].body.client_message_id,f.requests[1].body.client_message_id);assert.equal(f.writes,1);assert.equal(f.sessions,1);assert.match(output,/已恢复首次结果/);assert.match(output,/恢复连接/);
});

test('new terminal process replays the saved completed answer without executing again',async t=>{
 const f=await networkFixture(t);await f.run('把鼠标加入购物车\n/exit\n');const output=await f.run('/retry\n/exit\n');
 assert.equal(f.requests.length,2);assert.equal(f.requests[0].body.client_message_id,f.requests[1].body.client_message_id);assert.equal(f.writes,1);assert.equal(f.sessions,1);assert.match(output,/已恢复首次结果/);assert.match(output,/已恢复上一会话，输入 \/new 开始新会话/);
});

test('same content intentionally sent after confirmed completion is a new logical message',async t=>{
 const f=await networkFixture(t);await f.run('把鼠标加入购物车\n/retry\n把鼠标加入购物车\n/retry\n/exit\n');
 assert.equal(f.requests.length,4);assert.equal(f.writes,2);assert.notEqual(f.requests[0].body.client_message_id,f.requests[2].body.client_message_id);assert.equal(f.requests[2].body.client_message_id,f.requests[3].body.client_message_id);
});

test('restored terminal shows the session hint and /new creates an isolated session',async t=>{
 const f=await networkFixture(t);
 const first=await f.run('推荐耳机\n/exit\n');
 assert.doesNotMatch(first,/已恢复上一会话/);
 const second=await f.run('/new\n推荐手机\n/exit\n');
 assert.match(second,/已恢复上一会话，输入 \/new 开始新会话/);
 assert.equal(f.sessions,2);
 assert.match(f.requests[0].url,/stable_session_1/);
 assert.match(f.requests[2].url,/stable_session_2/);
 assert.notEqual(f.requests[0].body.client_message_id,f.requests[2].body.client_message_id);
});
 
test('a pending restored session still blocks /new and exposes /retry',async t=>{
 const f=await networkFixture(t), pending=f.seedPending();
 const output=await f.run('/new\n/retry\n/exit\n');
 assert.match(output,/已恢复上一会话/);
 assert.match(output,/发现待确认消息.*输入 \/retry/);
 assert.match(output,/不能换会话绕过重试/);
 assert.equal(f.sessions,0);
 assert.equal(f.writes,1);
 assert.ok(f.requests.every(entry=>entry.body.client_message_id===pending.client_message_id && entry.url.includes(pending.session_id)));
});
