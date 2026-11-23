import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import {once} from 'node:events';
import {spawn} from 'node:child_process';
import {mkdtemp,rm,readFile,writeFile,readdir} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

const realPath=new URL('../outputs/终端重复输出与MacBook误判-20261105/replay-events.json',import.meta.url);
const send=(res,e)=>res.write(`id: ${e.seq}\nevent: ${e.type}\ndata: ${JSON.stringify(e)}\n\n`);
export async function terminalFixture(t,events,{dir,drop=false,input='查询商品\n/exit\n'}={}){
 dir??=await mkdtemp(join(tmpdir(),'shop-terminal-render-'));t.after(()=>rm(dir,{recursive:true,force:true}));
 let posts=0,gets=0;const cursors=[];
 const server=http.createServer(async(req,res)=>{
  let raw='';for await(const chunk of req)raw+=chunk;
  if(req.url.endsWith('/health')||req.url.endsWith('/auth/logout'))return res.end('{}');
  if(req.url.endsWith('/auth/login'))return res.end(JSON.stringify({token:'local',account:{account_id:'fixture',role:'user'}}));
  if(req.url.endsWith('/agent/sessions'))return res.end('{"session_id":"s"}');
  if(req.url.endsWith('/messages:stream')||req.url.includes('/events?')){
   res.setHeader('Content-Type','text/event-stream');
   if(req.method==='POST'){
    posts++;
    if(drop){for(const e of events.slice(0,2))send(res,e);return setTimeout(()=>res.destroy(),30);}
   }else{gets++;cursors.push(Number(new URL(req.url,'http://local').searchParams.get('after_seq')));}
   // Intentional duplicate retransmission; cursor must consume each seq once.
   for(const e of events)send(res,e);return res.end();
  }
  res.statusCode=404;res.end('{}');
 });
 server.listen(0,'127.0.0.1');await once(server,'listening');t.after(()=>server.close());
 const child=spawn(process.execPath,['scripts/chat-user.mjs'],{cwd:new URL('..',import.meta.url),env:{...process.env,API_BASE_URL:`http://127.0.0.1:${server.address().port}/api/v1`,SHOP_CHAT_STATE_DIR:dir},stdio:['pipe','pipe','pipe']});
 let output='';child.stdout.on('data',b=>output+=b);child.stderr.on('data',b=>output+=b);child.stdin.end(input);const[code]=await once(child,'exit');assert.equal(code,0,output);
 const file=(await readdir(dir)).find(x=>x.endsWith('.json'));const state=JSON.parse(await readFile(join(dir,file),'utf8'));
 return{output,state,posts,gets,cursors};
}

test('real 20261105 paired replay renders one body and checkpoints every event',async t=>{
 const events=JSON.parse(await readFile(realPath,'utf8'));
 const expected=events.filter(e=>e.type==='text_delta').map(e=>e.delta).join('');
 const {output,state}=await terminalFixture(t,events);
 if(process.env.SHOP_TERMINAL_REPLAY_OUTPUT)await writeFile(process.env.SHOP_TERMINAL_REPLAY_OUTPUT,output);
 const displayed=output.split('AI 正在处理……\n')[1].split('\n[生成状态]')[0].split('\n可继续问：')[0];
 assert.equal(displayed.trim(),expected.trim(),'actual chat-user must print only text_delta, with no whitespace-only terminal replay');
 assert.equal(state.last.last_seq,events.at(-1).seq);assert.equal(state.last.events.length,events.length);
 assert.doesNotMatch(output,/完整回答，替换此前内容/);
});

test('legitimate repetition, markdown and paired events survive reconnect unchanged',async t=>{
 const parts=['\n  ```text\n','重复。','重复。','\n  列表\n\n','  ```\n'];
 let seq=0;const events=[{seq:++seq,type:'message_start',run_id:'r'}];
 for(const delta of parts){events.push({seq:++seq,run_id:'r',type:'content_delta',part:{type:'text',content:delta}},{seq:++seq,run_id:'r',type:'text_delta',delta});}
 events.push({seq:++seq,run_id:'r',type:'content_delta',part:{type:'product_card',product:{productId:'p1',name:'卡片',price:'1'}}},{seq:++seq,run_id:'r',type:'thinking_delta',step:{id:'a',status:'done',summary:'思考'}},{seq:++seq,run_id:'r',type:'message_end',run_status:'failed',generation:{generation_status:'partial'},snapshot:{content:parts.join('').trim(),blocks:[{type:'product_card',product:{productId:'p1',name:'卡片',price:'1'}}]}});
 const {output,state,posts,gets,cursors}=await terminalFixture(t,events,{drop:true});
 assert.equal(posts,1);assert.equal(gets,1);assert.equal(cursors[0],2);assert.ok(output.includes(parts.join('')));
 assert.equal(output.split('重复。').length-1,2,output);assert.equal(output.split('[商品] 卡片').length-1,1,output);
 assert.equal(state.last.last_seq,seq);assert.equal(state.last.events.length,events.length);assert.match(output,/运行：failed/);
});

test('real changed and compacted snapshots have explicit append-log semantics',async t=>{
 const events=[
 {seq:1,type:'message_start',run_id:'r'},
 {seq:2,type:'text_delta',run_id:'r',delta:'早期正文'},
 {seq:30,type:'snapshot',run_id:'r',run_status:'running',snapshot:{content:'压缩后的正确正文',blocks:[]}},
 {seq:31,type:'text_delta',run_id:'r',delta:'，继续。'},
 {seq:32,type:'message_end',run_id:'r',run_status:'canceled',generation:{generation_status:'partial'},snapshot:{content:'\n压缩后的正确正文，继续。\n',blocks:[]}},
 ];
 const {output,state}=await terminalFixture(t,events);
 assert.equal(output.split('[快照更新：').length-1,1,output);assert.match(output,/此前内容仍保留在输出日志中/);
 assert.equal(output.split('压缩后的正确正文').length-1,1,output);assert.match(output,/运行：canceled/);
 assert.equal(state.last.last_seq,32);assert.deepEqual(state.last.events.map(e=>e.seq),[30,31,32]);
});

test('outbox saved paired events rebuild once across actual terminal processes',async t=>{
 const dir=await mkdtemp(join(tmpdir(),'shop-terminal-rebuild-'));t.after(()=>rm(dir,{recursive:true,force:true}));
 const events=[{seq:1,type:'message_start',run_id:'r'},{seq:2,type:'content_delta',run_id:'r',part:{type:'text',content:'已保存的正文'}},{seq:3,type:'text_delta',run_id:'r',delta:'已保存的正文'},{seq:4,type:'message_end',run_id:'r',run_status:'failed',snapshot:{content:'\n已保存的正文\n',blocks:[]}}];
 // Keep one server URL so the outbox identity really is shared across processes.
 let posts=0,gets=0;
 const server=http.createServer(async(req,res)=>{
  for await(const _ of req){};
  if(req.url.endsWith('/health')||req.url.endsWith('/auth/logout'))return res.end('{}');
  if(req.url.endsWith('/auth/login'))return res.end(JSON.stringify({token:'local',account:{account_id:'fixture',role:'user'}}));
  if(req.url.endsWith('/agent/sessions'))return res.end('{"session_id":"s"}');
  if(req.url.endsWith('/messages:stream')){posts++;res.setHeader('Content-Type','text/event-stream');events.forEach(e=>send(res,e));return res.end();}
  if(req.url.includes('/events?')){gets++;res.setHeader('Content-Type','text/event-stream');events.forEach(e=>send(res,e));return res.end();}
  res.statusCode=404;res.end('{}');
 });server.listen(0,'127.0.0.1');await once(server,'listening');t.after(()=>server.close());
 async function run(input){
  const child=spawn(process.execPath,['scripts/chat-user.mjs'],{cwd:new URL('..',import.meta.url),env:{...process.env,API_BASE_URL:`http://127.0.0.1:${server.address().port}/api/v1`,SHOP_CHAT_STATE_DIR:dir},stdio:['pipe','pipe','pipe']});
  let output='';child.stdout.on('data',b=>output+=b);child.stderr.on('data',b=>output+=b);child.stdin.end(input);
  const [code]=await once(child,'exit');assert.equal(code,0,output);return output;
 }
 const first=await run('查询\n/exit\n'),second=await run('/retry\n/exit\n');
 for(const output of [first,second]){assert.equal(output.split('已保存的正文').length-1,1,output);assert.match(output,/运行：failed/);}
 assert.equal(posts,1);assert.equal(gets,0,'completed saved terminal must not resubscribe or execute');
});
