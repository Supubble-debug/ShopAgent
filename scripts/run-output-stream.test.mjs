import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import {once} from 'node:events';
import {spawn} from 'node:child_process';
import {mkdtemp,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

test('actual terminal SSE consumer reconnects original run, skips replay duplicates and fills a gap', async t => {
  const dir=await mkdtemp(join(tmpdir(),'shopagent-stream-'));
  t.after(()=>rm(dir,{recursive:true,force:true}));
  let sends=0,subscriptions=0;
  const card={type:'product_card',product:{productId:'p1',name:'测试商品',price:'10'}};
  const events=[
    {seq:1,type:'message_start'},
    {seq:2,type:'text_delta',delta:'前文'},
    {seq:3,type:'block_delta',block:card},
    {seq:4,type:'text_delta',delta:'后文'},
    {seq:5,type:'message_end',run_status:'completed',snapshot:{content:'前文后文',blocks:[card]}},
  ].map(e=>({...e,run_id:'original_run'}));
  const send=(res,e)=>res.write(`id: ${e.seq}\nevent: ${e.type}\ndata: ${JSON.stringify(e)}\n\n`);
  const server=http.createServer(async(req,res)=>{
    let body='';for await(const chunk of req)body+=chunk;
    res.setHeader('Content-Type','application/json');
    if(req.url.endsWith('/health')||req.url.endsWith('/auth/logout'))return res.end('{}');
    if(req.url.endsWith('/auth/login'))return res.end(JSON.stringify({token:'t',account:{account_id:'account',role:'user'}}));
    if(req.url.endsWith('/agent/sessions'))return res.end('{"session_id":"s"}');
    if(req.url.endsWith('/messages:stream')){
      sends++;assert.ok(JSON.parse(body).client_message_id);
      res.setHeader('Content-Type','text/event-stream');
      res.write(': heartbeat\n\n');for(const event of events.slice(0,3))send(res,event);
      setTimeout(()=>res.destroy(),50);return;
    }
    if(req.url.includes('/agent/runs/original_run/events')){
      subscriptions++;assert.equal(new URL(req.url,'http://test').searchParams.get('after_seq'),'3');
      res.setHeader('Content-Type','text/event-stream');
      if(subscriptions===1){send(res,events[4]);return res.end();} // Gap: seq 4 missing.
      for(const event of events.slice(1))send(res,event); // Includes seq 2/3 duplicates.
      return res.end();
    }
    res.statusCode=404;res.end('{}');
  });
  server.listen(0,'127.0.0.1');await once(server,'listening');t.after(()=>server.close());
  const child=spawn(process.execPath,['scripts/chat-user.mjs'],{cwd:new URL('..',import.meta.url),env:{...process.env,API_BASE_URL:`http://127.0.0.1:${server.address().port}/api/v1`,SHOP_CHAT_STATE_DIR:dir},stdio:['pipe','pipe','pipe']});
  let output='';child.stdout.on('data',chunk=>output+=chunk);child.stderr.on('data',chunk=>output+=chunk);
  child.stdin.end('查询商品\n/exit\n');const [code]=await once(child,'exit');
  assert.equal(code,0,output);assert.equal(sends,1);assert.equal(subscriptions,2);
  assert.equal(output.split('前文').length-1,1,output);
  assert.equal(output.split('后文').length-1,1,output);
  assert.equal(output.split('测试商品').length-1,1,output);
  assert.match(output,/运行：completed/);assert.doesNotMatch(output,/请求失败/);
});
