// Read-only diagnostics for the local RAG manual acceptance. Never prints tokens/keys.
import { writeFile } from 'node:fs/promises';
const args=process.argv.slice(2);
const option=name=>{const i=args.indexOf(name);return i<0?'':args[i+1]??'';};
const base=(process.env.API_BASE_URL??'http://127.0.0.1:8080/api/v1').replace(/\/$/,'');
const run=option('--run');const query=option('--query');const title=option('--title');const out=option('--out');
if(!run&&!query&&!title){console.error('用法：--run RUN_ID / --query 查询 / --title 资料名，可加 --out 路径');process.exit(2);}
let token='';
async function request(path,method='GET',body){
 const response=await fetch(base+path,{method,headers:{...(token?{Authorization:'Bearer '+token}:{}),...(body?{'Content-Type':'application/json'}:{})},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(20000)});
 if(!response.ok)throw new Error('diagnostic_http_'+response.status);
 return response.json();
}
try{
 token=(await request('/auth/login','POST',{username:process.env.SHOP_ADMIN_USERNAME??'admin',password:process.env.SHOP_ADMIN_PASSWORD??'admin123456'})).token;
 const result={checked_at:new Date().toISOString(),api_base:base};
 if(run){result.run_id=run;result.trace=await request('/admin/agent/runs/'+encodeURIComponent(run)+'/trace');}
 if(query||title)result.retrieval=await request('/eval/rag','POST',{query:query||title,top_k:8});
 if(title){const docs=await request('/admin/documents?page_size=100');result.documents=(docs.items??[]).filter(d=>d.title===title);result.selected_document_evidence=(result.retrieval.items??[]).filter(d=>d.title===title);}
 const text=JSON.stringify(result,null,2)+'\n';
 if(out){await writeFile(out,text,{mode:0o600});console.log('已保存诊断：'+out);}else console.log(text);
}catch(error){console.error(error.message==='fetch failed'?'local_api_unreachable':error.message);process.exitCode=1;}
finally{if(token)await request('/auth/logout','POST',{}).catch(()=>{});}
