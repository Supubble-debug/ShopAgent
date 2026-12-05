#!/usr/bin/env python3
"""Export this task's delta against its captured dirty-workspace baseline, not HEAD."""
import argparse,difflib,hashlib,json,pathlib
root=pathlib.Path(__file__).resolve().parents[1]
p=argparse.ArgumentParser(description=__doc__);p.add_argument('--baseline',type=pathlib.Path,default=pathlib.Path('/tmp/shopagent-terminal-product-baseline'));p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/terminal-product-inquiry');a=p.parse_args();out=a.out.resolve()
existing=json.loads((a.baseline/'files.json').read_text())
new=['scripts/chat-answer-display.mjs','scripts/chat-answer-display.test.mjs','scripts/terminal-replay-render.test.mjs',
'scripts/test-terminal-product-inquiry.py','scripts/audit-product-inquiry-prompts.py','scripts/report-terminal-product-inquiry.py','scripts/patch-terminal-product-inquiry.py',
'backend/src/domain/product_presence.go','backend/src/store/product_presence.go','backend/src/store/conversation_evidence.go',
'backend/src/agent/product_user_evidence.go','backend/src/agent/product_presence.go','backend/src/agent/product_user_evidence_test.go','backend/src/agent/product_inquiry_mysql_test.go',
'docs/TERMINAL_PRODUCT_INQUIRY_FIX.md']
# Small reviewable evidence; full JSONL/case evidence stays beside the patch.
new += [str(p.relative_to(root)) for p in [out/'results.json',out/'terminal-before.txt',out/'terminal-after.txt',out/'terminal-red-test.txt',out/'terminal-tests.tap']]
new += [str(p.relative_to(root)) for p in sorted((out/'prompt-audit').glob('*')) if p.is_file()]
patch=[];manifest=[]
def sha(data):return hashlib.sha256(data).hexdigest()
for name in dict.fromkeys(existing+new):
    current=root/name
    if name in existing:
        old=a.baseline/name
        if not old.exists():old=a.baseline/name.replace('/','__')
        before=old.read_bytes()
    else:before=b''
    after=current.read_bytes()
    if after==before:continue
    manifest.append({'path':name,'before_sha256':sha(before) if name in existing else None,'after_sha256':sha(after),'kind':'modify' if name in existing else 'add'})
    patch.append('diff --git a/'+name+' b/'+name+'\n')
    if name not in existing:patch.append('new file mode 100644\n')
    for line in difflib.unified_diff(before.decode().splitlines(True),after.decode().splitlines(True),fromfile='a/'+name if name in existing else '/dev/null',tofile='b/'+name):
        patch.append(line)
        if not line.endswith('\n'):patch.append('\n\\ No newline at end of file\n')
(out/'incremental.patch').write_text(''.join(patch))
(out/'incremental-manifest.json').write_text(json.dumps({'baseline':'workspace contents captured before this task; not Git HEAD','files':manifest,'full_validation_evidence_included_in_patch':False,'patch_sha256':sha((out/'incremental.patch').read_bytes())},ensure_ascii=False,indent=2)+'\n')
print(json.dumps({'changed_files':len(manifest),'patch_bytes':(out/'incremental.patch').stat().st_size,'manifest':'incremental-manifest.json'}))
