// Only disposable, hash-verified manual-acceptance documents in this local socket DB.
// Default is dry-run. Existing chat traces and unrelated documents are preserved.
import { readFile, mkdir, writeFile } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'..');
const apply=process.argv.includes('--apply');const includeUser=process.argv.includes('--include-user');
const fixtures=JSON.parse(await readFile(path.join(root,'outputs/RAG第一阶段-验收资料/manifest.json'),'utf8')).filter(f=>includeUser||f.code!=='C729');
const mysql=path.join(root,'.local/tools/mysql/bin/mysql');
const common=['--defaults-extra-file='+path.join(root,'.local/mysql-client.cnf'),'--protocol=SOCKET','--socket='+path.join(root,'.local/run/mysql.sock')];
const quote=s=>"'"+s.replaceAll("'","''")+"'";
const condition=fixtures.map(f=>`(title=${quote(f.title)} AND SHA2(content,256)=${quote(createHash('sha256').update(f.content).digest('hex'))})`).join(' OR ');
function sql(query){return execFileSync(mysql,[...common,'--batch','--skip-column-names','xzxg_shop','-e',query],{encoding:'utf8',stdio:['ignore','pipe','pipe']}).trim();}
try{
 const rows=sql(`SELECT document_id,title FROM knowledge_documents WHERE ${condition}`);
 const documents=rows?rows.split('\n').map(row=>{const [id,title]=row.split('\t');if(!/^doc_[0-9]+$/.test(id))throw new Error('unexpected_id');return{id,title};}):[];
 console.log(JSON.stringify({dry_run:!apply,include_user_fixture:includeUser,documents},null,2));
 if(apply&&documents.length){
  const ids=documents.map(d=>quote(d.id)).join(',');const directory=path.join(root,'.local/run/rag-phase1-backup','cleanup-'+Date.now());
  await mkdir(directory,{recursive:true,mode:0o700});
  for(const [table,where] of [['knowledge_documents',`document_id IN (${ids})`],['knowledge_chunks',`source IN (${ids}) OR document_id IN (${ids})`]]){
   const backup=execFileSync(path.join(root,'.local/tools/mysql/bin/mysqldump'),[...common,'--single-transaction','--no-tablespaces','--no-create-info','--complete-insert','--where='+where,'xzxg_shop',table],{encoding:'utf8',stdio:['ignore','pipe','pipe']});
   await writeFile(path.join(directory,table+'.sql'),backup,{mode:0o600});
  }
  sql(`START TRANSACTION; DELETE FROM knowledge_chunks WHERE source IN (${ids}) OR document_id IN (${ids}); DELETE FROM knowledge_documents WHERE document_id IN (${ids}); COMMIT;`);
  console.log(JSON.stringify({removed_documents:documents.length,backup_directory:directory,chat_traces:'preserved'}));
 }
}catch{console.error('cleanup_failed: verify the local socket, credentials file and schema; no credentials printed');process.exitCode=1;}
