// Local-only product/document experiment. Defaults to dry-run; never changes cases or sources.
import {readFile,writeFile,mkdir,appendFile} from 'node:fs/promises';
import {createHash,randomUUID} from 'node:crypto';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');
const args=process.argv.slice(2);const mode=args.shift()??'prepare';let apply=false,manifestFile='';
while(args.length){const arg=args.shift();if(arg==='--apply')apply=true;else if(arg==='--dry-run')apply=false;else if(arg==='--manifest'&&args.length)manifestFile=path.resolve(args.shift());else throw Error('usage: prepare|verify|cleanup [--apply] [--manifest FILE]');}
if(!['prepare','verify','cleanup'].includes(mode))throw Error('invalid_mode');
const api='http://127.0.0.1:8080/api/v1';let tokens={};
async function request(url,{role='merchant',method='GET',body}={}){if(!tokens[role]){const res=await fetch(api+'/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:role,password:role+'123456'})});if(!res.ok)throw Error('local_login_failed');tokens[role]=(await res.json()).token;}
 const res=await fetch(api+url,{method,headers:{Authorization:'Bearer '+tokens[role],'Content-Type':'application/json'},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(20000)});if(!res.ok)throw Error('http_'+res.status);return res.json();}
const hash=s=>createHash('sha256').update(s).digest('hex');
async function save(file,value){await writeFile(file,JSON.stringify(value,null,2)+'\n',{mode:0o600});}
const docs=JSON.parse(await readFile(path.join(root,'quality/data/eval/rag_quality_v1/documents.json'),'utf8'));
const registry=JSON.parse(await readFile(path.join(root,'.local/run/rag-quality/registry.json'),'utf8'));
let experiment;
async function event(data){if(manifestFile)await appendFile(manifestFile+'.attempts.jsonl',JSON.stringify({at:new Date().toISOString(),...data})+'\n',{mode:0o600});}
try{
 if(manifestFile){experiment=JSON.parse(await readFile(manifestFile,'utf8'));if(experiment.type!=='product_document_association_experiment'||experiment.api_base!==api)throw Error('unexpected_manifest');}
 if(mode==='prepare'){
  if(!experiment){
   const id=new Date().toISOString().replace(/[-:.]/g,'')+'_'+randomUUID().slice(0,8);
   experiment={type:'product_document_association_experiment',id,api_base:api,created_at:new Date().toISOString(),condition:'Original four documents linked to four newly created synthetic products; product catalogue and associations differ from original baseline. Original questions, content, expected facts, rubric, model and retrieval strategy unchanged. Main 20-case run remains unscoped; separate product-scoped verification.',documents:[]};
   const names={shoe:'松岚虚构鞋具',lamp:'榆湾虚构照明',cup:'青屿虚构杯具',case:'岚港虚构旅行箱'};
   for(const source of docs){const registered=registry.documents[source.document_key];if(!registered?.created_by_this_suite)throw Error('not_registered_suite_document');const d=await request('/merchant/documents/'+registered.document_id);if(hash(d.content)!==source.content_sha256||d.title!==source.title||d.merchant_id!=='m_001'||d.product_id)throw Error('source_or_unbound_precondition_failed');
    experiment.documents.push({document_key:source.document_key,document_id:d.document_id,merchant_id:d.merchant_id,title:d.title,content_sha256:hash(d.content),chunk_ids:d.chunks.map(c=>c.chunkId),before_product_id:null,product_id:'qassoc_'+id.replaceAll('T','').replaceAll('Z','')+'_'+source.document_key,product_name:(names[source.document_key]??source.document_key)+'【RAG关联评测专用 '+id.slice(0,8)+'】',created_by_this_experiment:false,association_status:'planned'});
   }
   if(!apply){console.log(JSON.stringify({dry_run:true,experiment},null,2));process.exitCode=0;}else{const dir=path.join(root,'outputs/商品资料关联复测');await mkdir(dir,{recursive:true});manifestFile=path.join(dir,'condition_'+id+'.json');await save(manifestFile,experiment);}
  }
  if(apply){
   for(const entry of experiment.documents){
    await event({event:'create_product_and_bind_started',document_id:entry.document_id,product_id:entry.product_id});
    const detail=await request('/merchant/documents/'+entry.document_id);if(hash(detail.content)!==entry.content_sha256)throw Error('source_changed');
    const products=(await request('/merchant/products')).items;let product=products.find(p=>p.productId===entry.product_id);
    if(!product){product=await request('/merchant/products',{method:'POST',body:{product_id:entry.product_id,name:entry.product_name,brand:entry.product_name.slice(0,2),category_id:'c_phone',price:'0.01',stock_quantity:0,stock_status:'out_of_stock',tags:['虚构','RAG评测专用','非销售'],description:'仅用于商品与知识资料关联评测，不构成真实商品承诺；具体规则以关联的虚构资料为准。',document_ids:[entry.document_id]}});entry.created_by_this_experiment=true;}
    if(product.name!==entry.product_name||product.merchantId!==entry.merchant_id)throw Error('product_ownership_mismatch');
    const after=await request('/merchant/documents/'+entry.document_id);if(after.product_id!==entry.product_id||hash(after.content)!==entry.content_sha256)throw Error('association_not_verified');entry.association_status='bound';entry.after_product_id=after.product_id;entry.after_content_sha256=hash(after.content);await save(manifestFile,experiment);await event({event:'bound_verified',document_id:entry.document_id,product_id:entry.product_id});
   }
   experiment.applied_at=new Date().toISOString();await save(manifestFile,experiment);console.log('CONDITION '+manifestFile);
  }
 }
 if(mode==='verify'){
  if(!experiment)throw Error('manifest_required');const observations=[];
  for(const entry of experiment.documents){const source=docs.find(d=>d.document_key===entry.document_key);for(const querySource of docs){const result=await request('/eval/rag',{role:'admin',method:'POST',body:{query:querySource.title,product_id:entry.product_id,top_k:3}});const isolated=result.execution_status==='ok'&&result.channels.vector.status==='disabled'&&result.items.every(i=>i.document_id===entry.document_id);const coverage=source.facts.every(f=>result.items.some(i=>i.content.includes(f.support_text)));observations.push({product_id:entry.product_id,document_id:entry.document_id,query:querySource.title,isolated,all_source_facts_present:coverage,result});if(!isolated||(querySource===source&&!coverage))throw Error('scoped_retrieval_not_verified');}}
  const file=manifestFile+'.scoped-verification_'+new Date().toISOString().replace(/[-:.]/g,'')+'.json';await save(file,{created_at:new Date().toISOString(),checks:observations.length,passed:observations.filter(x=>x.isolated).length,observations});await event({event:'scoped_verification',proof:file,checks:observations.length});console.log('SCOPED_PROOF '+file);
 }
 if(mode==='cleanup'){
  if(!experiment)throw Error('manifest_required');const plan=[];
  for(const entry of experiment.documents){if(!entry.created_by_this_experiment){plan.push({product_id:entry.product_id,action:'skip_not_owned'});continue}
   const doc=await request('/merchant/documents/'+entry.document_id);const product=(await request('/merchant/products')).items.find(p=>p.productId===entry.product_id);
   if(hash(doc.content)!==entry.content_sha256||![undefined,'',entry.product_id].includes(doc.product_id)||(product&&product.name!==entry.product_name))throw Error('cleanup_state_changed');
   const linked=(await request('/merchant/products/'+entry.product_id+'/documents')).items;if(linked.some(d=>d.document_id!==entry.document_id))throw Error('cleanup_has_additional_documents');
   plan.push({product_id:entry.product_id,document_id:entry.document_id,action:'restore_unbound_then_soft_delete_owned_test_product',keeps:'original document/chunks, chats, traces and evaluation records'});
   if(apply){await event({event:'cleanup_started',product_id:entry.product_id});if(doc.product_id===entry.product_id)await request('/merchant/documents/'+entry.document_id+'/product',{method:'PATCH',body:{product_id:'',expected_product_id:entry.product_id}});if(product)await request('/merchant/products/'+entry.product_id,{method:'DELETE'});await event({event:'cleanup_done',product_id:entry.product_id});}
  }console.log(JSON.stringify({dry_run:!apply,plan},null,2));
 }
}catch(e){await event({event:'failed',code:e.message});console.error('experiment_failed: '+e.message+' (credentials omitted)');process.exitCode=1;}
finally{await Promise.allSettled(Object.values(tokens).map(token=>fetch(api+'/auth/logout',{method:'POST',headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:'{}'})));}
