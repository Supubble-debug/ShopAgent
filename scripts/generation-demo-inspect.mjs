// Read only, dedicated local demo API. Never prints auth tokens.
const base='http://127.0.0.1:18082/api/v1';let token;
async function api(p,body){const r=await fetch(base+p,{method:body?'POST':'GET',headers:{'Content-Type':'application/json',...(token?{Authorization:'Bearer '+token}:{})},body:body?JSON.stringify(body):undefined});if(!r.ok)throw Error('demo_http_'+r.status);return r.json();}
try{
 token=(await api('/auth/login',{username:'admin',password:'admin123456'})).token;
 const list=await api('/admin/agent/runs?page=1&page_size=30');const run=process.argv[2]?list.items.find(r=>r.run_id===process.argv[2]):list.items.find(r=>r.account_id==='acct_user_001');if(!run)throw Error('demo_run_not_found');
 const trace=await api('/admin/agent/runs/'+run.run_id+'/trace');
 console.log(JSON.stringify({run,trace:trace.items.filter(e=>e.stage==='generation'||e.stage==='delivery'||e.stage.startsWith('react.'))},null,2));
}finally{if(token)await api('/auth/logout',{}).catch(()=>{});}
