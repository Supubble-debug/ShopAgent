#!/usr/bin/env python3
"""Export only this task against its dirty-workspace baseline; validate separately."""
import argparse,difflib,hashlib,json,pathlib
root=pathlib.Path(__file__).resolve().parents[1];p=argparse.ArgumentParser(description=__doc__);p.add_argument('--baseline',type=pathlib.Path,default=pathlib.Path('/tmp/shopagent-knowledge-coverage-baseline'));p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/knowledge-coverage');a=p.parse_args();out=a.out.resolve()
existing=['backend/src/agent/'+x+'.go' for x in ['react','generation','tools','knowledge_recovery','knowledge_recovery_test']]
existing+=['backend/src/store/'+x+'.go' for x in ['knowledge','product_documents','product_documents_backfill','product_documents_integration_test','mysql']]
existing+=['backend/src/rag/types.go','backend/src/rag/ranker.go','backend/src/domain/types.go','backend/src/retrievalconfig/config.go','backend/cmd/rag-maintenance/main.go','backend/cmd/import-products/main.go','backend/migrations/001_mysql_schema.sql','backend/src/httpapi/generation_test.go','docs/PRODUCT_DOCUMENTS.md']
new=['backend/src/rag/identity.go','backend/src/store/knowledge_coverage.go','backend/src/store/knowledge_coverage_audit.go','backend/src/store/knowledge_coverage_test.go','backend/src/domain/knowledge_coverage.go','backend/src/agent/knowledge_convergence.go','backend/src/agent/knowledge_convergence_test.go','backend/src/agent/knowledge_coverage_mysql_test.go','backend/migrations/009_knowledge_coverage.sql','docs/KNOWLEDGE_COVERAGE_FIX.md']
new+=['scripts/'+x+'.py' for x in ['audit-knowledge-coverage','audit-knowledge-prompts','test-knowledge-coverage','report-knowledge-coverage','patch-knowledge-coverage']]
new+=[str(p.relative_to(root)) for p in [out/'results.json',out/'red/mysql-summary.json',out/'client-tests.tap',out/'android-tests.txt',out/'original-trace/evidence.json',out/'subscription-timeout-cleanup.json']]
new+=[str(p.relative_to(root)) for p in sorted((out/'prompt-audit').glob('*')) if p.is_file()]
patch=[];manifest=[]
sha=lambda b:hashlib.sha256(b).hexdigest()
for name in dict.fromkeys(existing+new):
 old=(a.baseline/name).read_bytes() if name in existing else b'';current=(root/name).read_bytes()
 if old==current:continue
 manifest.append({'path':name,'before_sha256':sha(old) if name in existing else None,'after_sha256':sha(current),'kind':'modify' if name in existing else 'add'})
 patch+=['diff --git a/'+name+' b/'+name+'\n']
 if name not in existing:patch+=['new file mode 100644\n']
 for line in difflib.unified_diff(old.decode().splitlines(True),current.decode().splitlines(True),fromfile='a/'+name if name in existing else '/dev/null',tofile='b/'+name):
  patch.append(line)
  if not line.endswith('\n'):patch.append('\n\\ No newline at end of file\n')
(out/'incremental.patch').write_bytes(''.join(patch).encode())
note=json.loads((a.baseline/'extra-baseline-note.json').read_text())
(out/'incremental-manifest.json').write_text(json.dumps({'baseline':'existing dirty workspace, not Git HEAD','extra_baseline_note':note,'files':manifest,'patch_sha256':sha((out/'incremental.patch').read_bytes()),'full_jsonl_and_case_evidence_in_patch':False},ensure_ascii=False,indent=2)+'\n')
print(json.dumps({'changed_files':len(manifest),'bytes':(out/'incremental.patch').stat().st_size}))
