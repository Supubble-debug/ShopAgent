// Default dry-run; only registered, suite-created, hash-matching synthetic documents.
import {readFile,mkdir,writeFile} from 'node:fs/promises';
import {execFileSync} from 'node:child_process';
import {fileURLToPath} from 'node:url';
import path from 'node:path';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');
const apply=process.argv.includes('--apply');
if(process.argv.slice(2).some(x=>!['--apply','--dry-run'].includes(x))){console.error('usage: cleanup_rag_quality.mjs [--apply]');process.exit(2);}
const registry=JSON.parse(await readFile(path.join(root,'.local/run/rag-quality/registry.json'),'utf8'));
if(!['http://127.0.0.1:8080/api/v1','http://localhost:8080/api/v1'].includes(registry.api_base))throw Error('cleanup_only_for_verified_local_main_database');
const mysql=path.join(root,'.local/tools/mysql/bin/mysql');const common=['--defaults-extra-file='+path.join(root,'.local/mysql-client.cnf'),'--protocol=SOCKET','--socket='+path.join(root,'.local/run/mysql.sock')];
const quote=s=>"'"+s.replaceAll("'","''")+"'";
function sql(query){return execFileSync(mysql,[...common,'--batch','--skip-column-names','xzxg_shop'],{input:query,encoding:'utf8',stdio:['pipe','pipe','pipe']}).trim();}
try{
 const selected=[];const skipped=[];
 for(const entry of Object.values(registry.documents)){
  if(!entry.created_by_this_suite||!/^doc_[0-9]+$/.test(entry.document_id)){skipped.push({document_id:entry.document_id,reason:'not_owned'});continue;}
  const line=sql(`SELECT title,SHA2(content,256) FROM knowledge_documents WHERE document_id=${quote(entry.document_id)};`);
  if(!line){skipped.push({document_id:entry.document_id,reason:'already_absent'});continue;}
  const [title,hash]=line.split('\t');if(title!==entry.title||hash!==entry.content_sha256){skipped.push({document_id:entry.document_id,reason:'source_changed'});continue;}
  selected.push(entry);
 }
 console.log(JSON.stringify({dry_run:!apply,selected:selected.map(d=>({document_id:d.document_id,title:d.title,content_sha256:d.content_sha256})),skipped},null,2));
 if(apply&&selected.length){
  const ids=selected.map(d=>quote(d.document_id)).join(',');const directory=path.join(root,'.local/run/rag-quality','cleanup-'+Date.now());await mkdir(directory,{recursive:true,mode:0o700});
  for(const [table,where]of [['knowledge_documents',`document_id IN (${ids})`],['knowledge_chunks',`document_id IN (${ids}) OR source IN (${ids})`]]){
   const backup=execFileSync(path.join(root,'.local/tools/mysql/bin/mysqldump'),[...common,'--single-transaction','--no-tablespaces','--no-create-info','--complete-insert','--where='+where,'xzxg_shop',table],{encoding:'utf8',stdio:['ignore','pipe','pipe']});await writeFile(path.join(directory,table+'.sql'),backup,{mode:0o600});
  }
  const guard=alias=>selected.map(d=>`(${alias}document_id=${quote(d.document_id)} AND ${alias}title=${quote(d.title)} AND SHA2(${alias}content,256)=${quote(d.content_sha256)})`).join(' OR ');
  sql(`START TRANSACTION; DELETE c FROM knowledge_chunks c JOIN knowledge_documents d ON (c.document_id=d.document_id OR c.source=d.document_id) WHERE ${guard('d.')}; DELETE FROM knowledge_documents WHERE ${guard('')}; COMMIT;`);
  console.log(JSON.stringify({removed_documents:selected.length,backup_directory:directory,eval_records_and_chat_traces:'preserved'}));
 }
}catch{console.error('local_cleanup_failed; credentials omitted');process.exitCode=1;}
