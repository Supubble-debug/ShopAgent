import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import {mkdtemp,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

const savings={status:'ok',preview:{total_amount:'100.00',discount_amount:'0.00',pay_amount:'100.00',lines:[]},claimable:[{coupon:{coupon_id:'c_test',name:'满50减20',threshold_amount:'50.00',discount_amount:'20.00'},additional_saving:'20.00'}]};
const order={order_id:'o_test',status:'pending_payment',total_amount:'100.00',discount_amount:'20.00',pay_amount:'80.00',items:[],discount_lines:[{name:'满50减20',amount:'20.00'}]};

async function fixture(t,input,{stream=false,check=false}={}){
 const directory=await mkdtemp(join(tmpdir(),'shopagent-client-test-'));t.after(()=>rm(directory,{recursive:true,force:true}));
 const calls=[];
 const server=http.createServer(async(req,res)=>{
  let raw='';for await(const chunk of req)raw+=chunk;
  calls.push({method:req.method,path:req.url,body:raw?JSON.parse(raw):undefined});
  res.setHeader('Content-Type','application/json');
  if(req.url.endsWith('/auth/login'))return res.end(JSON.stringify({token:'test-only',account:{role:'user',display_name:'测试用户'}}));
  if(req.url.endsWith('/health')||req.url.endsWith('/auth/logout'))return res.end('{}');
  if(req.url.startsWith('/api/v1/products?'))return res.end(JSON.stringify({items:[{productId:'p_test',name:'鼠标',price:'100.00'}]}));
  if(req.url==='/api/v1/cart')return res.end(JSON.stringify({items:[],summary:{}}));
  if(req.url==='/api/v1/cart/items')return res.end(JSON.stringify({items:[],summary:{},savings}));
  if(req.url==='/api/v1/cart/discount-preview')return res.end(JSON.stringify({...savings.preview,discount_amount:'20.00',pay_amount:'80.00'}));
  if(req.url.startsWith('/api/v1/coupons/available'))return res.end(JSON.stringify({items:[savings.claimable[0].coupon]}));
  if(req.url.startsWith('/api/v1/coupons/mine'))return res.end(JSON.stringify({items:[{status:'unused',coupon:savings.claimable[0].coupon}]}));
  if(req.url==='/api/v1/coupons/c_test/claim')return res.end(JSON.stringify({status:'unused',coupon:savings.claimable[0].coupon}));
  if(req.url.startsWith('/api/v1/orders?'))return res.end(JSON.stringify({items:[order]}));
  if(req.url==='/api/v1/agent/sessions')return res.end(JSON.stringify({session_id:'s_test'}));
  if(stream&&req.url.endsWith('/messages:stream')){
   res.setHeader('Content-Type','text/event-stream');
   for(const e of [
    {type:'block_delta',block:{type:'coupon_list',title:'可领取的优惠券',message:'候选券收益不可相加',items:[{...savings.claimable[0].coupon,claimable:true,additional_saving:'20.00'}]}},
    {type:'block_delta',block:{type:'discount_preview',summary:{total_amount:'100.00',discount_amount:'20.00',pay_amount:'80.00'}}},
    {type:'block_delta',block:{type:'order_summary',orders:[order]}},
    {type:'message_end',run_id:'r_test',run_status:'completed'}
   ])res.write(`data: ${JSON.stringify(e)}\n\n`);
   return res.end();
  }
  res.statusCode=404;res.end(JSON.stringify({message:'unexpected route '+req.url}));
 });
 server.listen(0,'127.0.0.1');await once(server,'listening');t.after(()=>server.close());
 const child=spawn(process.execPath,['scripts/chat-user.mjs',...(check?['--check']:[])],{cwd:new URL('..',import.meta.url),env:{...process.env,SHOP_CHAT_STATE_DIR:directory,API_BASE_URL:`http://127.0.0.1:${server.address().port}/api/v1`},stdio:['pipe','pipe','pipe']});
 let output='';child.stdout.on('data',b=>output+=b);child.stderr.on('data',b=>output+=b);
 child.stdin.end(input);const [code]=await once(child,'exit');assert.equal(code,0,output);
 return {output,calls};
}

test('terminal product-card add shows eligible coupons and claim/discount workflow',async t=>{
 const {output,calls}=await fixture(t,'/products 鼠标\n/add p_test 2\n/coupons\n/claim c_test\n/mycoupons\n/discount\n/orders\n/exit\n');
 assert.match(output,/满50减20/);assert.match(output,/领取后.*20\.00/);assert.match(output,/\/claim c_test/);
 assert.match(output,/原价.*100\.00/);assert.match(output,/优惠.*20\.00/);assert.match(output,/应付.*80\.00/);
 assert.equal(calls.filter(x=>x.path==='/api/v1/cart/items').length,1);
 assert.deepEqual(calls.find(x=>x.path==='/api/v1/cart/items').body,{product_id:'p_test',quantity:2});
 assert.equal(calls.filter(x=>x.path==='/api/v1/coupons/c_test/claim').length,1);
 assert.equal(calls.filter(x=>x.path.includes('messages:stream')).length,0);
});

test('terminal renders actual Agent coupon and discount cards',async t=>{
 const {output}=await fixture(t,'帮我加购鼠标\n/exit\n',{stream:true});
 assert.match(output,/满50减20/);assert.match(output,/\/claim c_test/);assert.match(output,/当前优惠|优惠试算/);
 assert.match(output,/优惠.*20\.00/);assert.match(output,/应付.*80\.00/);assert.match(output,/r_test/);
});

test('terminal rejects invalid add quantities without submitting writes',async t=>{
 const {calls}=await fixture(t,'/add p_test 0\n/add p_test -1\n/add p_test 1.5\n/add p_test abc\n/add p_test 2147483648\n/exit\n');
 assert.equal(calls.filter(x=>x.path==='/api/v1/cart/items').length,0);
});


test('terminal connection check avoids order reads and all business writes',async t=>{
 const {output,calls}=await fixture(t,'',{check:true});
 assert.match(output,/连接正常/);assert.match(output,/优惠查询正常/);
 assert.equal(calls.some(x=>x.path.startsWith('/api/v1/orders')),false);
 assert.equal(calls.filter(x=>x.method==='POST'&&!x.path.includes('/auth/')).length,0);
});
