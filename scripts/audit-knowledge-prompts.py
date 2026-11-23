#!/usr/bin/env python3
"""Read-only prompt provenance audit. Never runs application bootstrap or publishes config."""
import argparse, datetime, difflib, hashlib, json, pathlib, re, subprocess, urllib.parse, urllib.request
root=pathlib.Path(__file__).resolve().parents[1]
p=argparse.ArgumentParser(description=__doc__)
p.add_argument('--mysql-option-file',type=pathlib.Path,required=True)
p.add_argument('--database',required=True,help='Explicit database for SELECT in READ ONLY transaction')
p.add_argument('--nacos',default='http://127.0.0.1:8848')
p.add_argument('--group',default='XZXG_SHOP');p.add_argument('--namespace',default='')
p.add_argument('--out',type=pathlib.Path,default=root/'docs/validation/knowledge-coverage/prompt-audit')
a=p.parse_args();out=a.out.resolve();out.mkdir(parents=True,exist_ok=True)
keys={'agent.prompt.main_template':'DefaultMainAgentTemplatePrompt','agent.prompt.final_output_rules':'DefaultFinalOutputRulesPrompt','agent.prompt.tool_call_protocol':'DefaultToolCallProtocolPrompt'}
source=(root/'backend/src/configcenter/center.go').read_text()
def default(name):return re.search(r'const '+name+r' = `([\s\S]*?)`',source).group(1)
def digest(v):return hashlib.sha256(v.encode()).hexdigest()
def safe(v):
    # Prompt prose is expected here, never secret config domains or raw trace requests.
    if re.search(r'(?:sk-[A-Za-z0-9]{16,}|Bearer\s+[A-Za-z0-9_.-]{16,}|(?:api_key|password)\s*[=:]\s*[^\s,}]{8,})',v,re.I):
        raise ValueError('potential credential in selected prompt: refusing export')
    return v
quoted=','.join("'"+k+"'" for k in keys)
query=f"""START TRANSACTION READ ONLY;
SELECT JSON_OBJECT('record_kind','active_prompt','prompt_key',prompt_key,'version',version,'status',status,'prompt_id',prompt_id,'content',content,'published_at',published_at) FROM agent_prompts WHERE prompt_key IN ({quoted}) AND status='active' ORDER BY prompt_key,version DESC;
SELECT JSON_OBJECT('record_kind','publish_record','record_id',record_id,'prompt_key',prompt_key,'prompt_id',prompt_id,'version',version,'nacos_data_id',nacos_data_id,'created_at',created_at) FROM agent_prompt_publish_records WHERE prompt_key IN ({quoted}) ORDER BY created_at DESC,record_id DESC LIMIT 20;
ROLLBACK;"""
mysql=root/'.local/tools/mysql/bin/mysql'
r=subprocess.run([str(mysql),'--defaults-extra-file='+str(a.mysql_option_file.resolve()),'--default-character-set=utf8mb4','--batch','--raw','--skip-column-names',a.database,'-e',query],capture_output=True,text=True)
if r.returncode:raise SystemExit('read-only prompt SQL failed; no response/credentials exported')
rows=[json.loads(v) for v in r.stdout.splitlines() if v.strip()]
active={}
for row in rows:
    if row['record_kind']=='active_prompt' and row['prompt_key'] not in active:active[row['prompt_key']]=row
nacos={};nacos_reads=[]
for data_id in ['xzxg-shop-app-config.json','xzxg-shop-rag-config.json','xzxg-shop-infra-config.json','xzxg-shop-prompt-config.json']:
    params={'dataId':data_id,'group':a.group}
    if a.namespace:params['tenant']=a.namespace
    url=a.nacos.rstrip('/')+'/nacos/v1/cs/configs?'+urllib.parse.urlencode(params)
    try:
        with urllib.request.urlopen(url,timeout=4) as response:doc=json.load(response)
        count=0
        for row in doc.get('prompts',[])+doc.get('configs',[]):
            key=row.get('prompt_key',row.get('config_key'))
            if key in keys:
                text=safe(row.get('content',row.get('config_value','')));nacos[key]={'data_id':data_id,'content':text};count+=1
        nacos_reads.append({'method':'GET','data_id':data_id,'status':'read','selected_count':count})
    except Exception as e:nacos_reads.append({'method':'GET','data_id':data_id,'status':'unavailable','error_type':type(e).__name__,'http_status':getattr(e,'code',None)})
report={'recorded_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),'validation_kind':'read_only_current_published_sources_not_deployed_change','database':a.database,'sql_transaction':'READ ONLY; SELECT agent_prompts; ROLLBACK','nacos_reads':nacos_reads,'publish_records':[row for row in rows if row['record_kind']=='publish_record'],'runtime_priority':'Runtime.stringConfig: active agent_prompts by highest version, else source fallback; with non-nil store agent.prompt.* does not consult Nacos map','keys':[]}
for key,name in keys.items():
    current=safe(default(name));published=active.get(key);remote=nacos.get(key)
    entry={'key':key,'source_default_sha256':digest(current),'runtime_source':'database_active' if published else 'source_default','published':None,'nacos':None}
    (out/(key+'.proposed.txt')).write_text(current+'\n')
    if published:
        text=safe(published['content']);entry['published']={k:v for k,v in published.items() if k!='content'};entry['published'].update(sha256=digest(text),matches_proposed=text==current)
        (out/(key+'.published.txt')).write_text(text+'\n')
        (out/(key+'.published-to-proposed.diff')).write_text(''.join(difflib.unified_diff(text.splitlines(True),current.splitlines(True),fromfile='published/'+key,tofile='proposed/'+key)))
    if remote:
        entry['nacos']={'data_id':remote['data_id'],'sha256':digest(remote['content']),'matches_proposed':remote['content']==current,'matches_published':bool(published and remote['content']==published['content'])}
    report['keys'].append(entry)
suffix=re.search(r'const knowledgeFinalRules = `([\s\S]*?)`',(root/'backend/src/agent/knowledge_convergence.go').read_text()).group(1)
(out/'runtime-knowledge-rules.txt').write_text(suffix+'\n')
base=active.get('agent.prompt.main_template',{}).get('content',default('DefaultMainAgentTemplatePrompt'))
(out/'active-template-plus-runtime-rules.diff').write_text(''.join(difflib.unified_diff((base+'\n').splitlines(True),(base+'\n\n'+suffix+'\n').splitlines(True),fromfile='current-active-base-template',tofile='proposed-code-assembled-template-with-new-knowledge-rules')))
report['code_suffix']={'source':'backend/src/agent/knowledge_convergence.go:knowledgeFinalRules','sha256':digest(suffix),'loading':'appended by reactSystemPromptForPlan after active/default base assembly','running_process_updated':False,'configuration_published':False}
(out/'report.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
print(json.dumps(report,ensure_ascii=False,indent=2))
