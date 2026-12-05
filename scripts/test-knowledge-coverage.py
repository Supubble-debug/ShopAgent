#!/usr/bin/env python3
"""Knowledge coverage regressions: synthetic providers and explicitly isolated MySQL; never MYSQL_DSN."""
import argparse, configparser, datetime, json, os, pathlib, subprocess, sys

root = pathlib.Path(__file__).resolve().parents[1]
p = argparse.ArgumentParser(description=__doc__)
p.add_argument('--mysql', action='store_true', help='Use explicit SHOPAGENT_RAG_TEST_DSN (test database prefix required by ragtest)')
p.add_argument('--mysql-option-file', type=pathlib.Path, help='Local test admin credentials; constructs only a rag_phase1_test_context DSN')
p.add_argument('--matrix-only', action='store_true')
p.add_argument('--race', action='store_true')
p.add_argument('--run', help='Optional Go test name pattern')
p.add_argument('--count',type=int,default=1)
p.add_argument('--out', type=pathlib.Path, default=root / 'docs/validation/knowledge-coverage')
a = p.parse_args()
use_mysql = a.mysql or a.mysql_option_file is not None
out = a.out.resolve(); out.mkdir(parents=True, exist_ok=True)
env = os.environ.copy()
for key in ('MYSQL_DSN', 'DASHSCOPE_API_KEY', 'OPENAI_API_KEY', 'AI_API_KEY', 'SHOPAGENT_RAG_LIVE_REPORT', 'GENERATION_TEST_OUTPUT'):
    env.pop(key, None)
env.update(SHOPAGENT_RAG_LIVE='0', SHOPAGENT_CONTEXT_TEST_REPORT_DIR=str(out / 'cases'), GOCACHE=str(root / '.local/cache/go-build'), GOMODCACHE=str(root / '.local/cache/go-mod'), GOTOOLCHAIN='local', GOFLAGS='-buildvcs=false', CGO_ENABLED='1' if a.race else '0', GOMAXPROCS='4')
if a.mysql_option_file:
    parser = configparser.ConfigParser(interpolation=None)
    if not parser.read(a.mysql_option_file):
        p.error('test MySQL option file unavailable')
    c = parser['client']; user = c.get('user', ''); password = c.get('password', '')
    if not user or any(ch in user for ch in ':@/\n\r'):
        p.error('invalid test administrator username')
    if c.get('socket'):
        transport = 'unix(' + c['socket'] + ')'
    else:
        host = c.get('host', '127.0.0.1'); port = c.getint('port', 3306)
        if host not in ('127.0.0.1', 'localhost', '::1'):
            p.error('option-file convenience mode accepts only a local test server')
        transport = 'tcp(' + host + ':' + str(port) + ')'
    # This is never derived from, or connected using, the business MYSQL_DSN.
    env['SHOPAGENT_RAG_TEST_DSN'] = user + ':' + password + '@' + transport + '/rag_phase1_test_context?parseTime=true&loc=Local'
if not use_mysql:
    env.pop('SHOPAGENT_RAG_TEST_DSN', None)
elif not env.get('SHOPAGENT_RAG_TEST_DSN'):
    p.error('--mysql requires an explicit isolated-test DSN or --mysql-option-file')
go = root / '.local/tools/go/bin/go'
command = [str(go) if go.exists() else 'go', 'test', '-json', '-count='+str(max(1,a.count)), '-timeout=240s']
if a.race:
    command += ['-race']
if a.matrix_only:
    command += ['./src/agent', './src/httpapi', './src/store', '-run', '^TestKnowledgeCoverage']
else:
    command += ['./...']
if a.run:command += ['-run',a.run]
mode = ('mysql' if use_mysql else 'offline') + ('-race' if a.race else '')
env['SHOPAGENT_CONTEXT_TEST_REPORT_DIR'] = str(out / 'cases' / mode)
log = out / (mode + '-tests.jsonl')
with log.open('w') as f:
    result = subprocess.run(command, cwd=root / 'backend', env=env, stdout=f, stderr=subprocess.STDOUT)
counts = dict(passed=0, skipped=0, failed=0)
packages = dict(passed=[], failed=[])
for line in log.read_text().splitlines():
    try: row = json.loads(line)
    except json.JSONDecodeError: continue
    action = row.get('Action')
    if row.get('Test') and action in ('pass', 'skip', 'fail'):
        counts[{'pass':'passed', 'skip':'skipped', 'fail':'failed'}[action]] += 1
    elif not row.get('Test') and action in ('pass', 'fail'):
        packages['passed' if action == 'pass' else 'failed'].append(row['Package'])
summary = dict(validation_kind='isolated_mysql_transactions_with_synthetic_provider' if use_mysql else 'offline_synthetic_provider', recorded_at=datetime.datetime.now(datetime.timezone.utc).isoformat(), command=command, exit_code=result.returncode, test_items_including_subtests=counts, packages=packages, business_dsn_available_to_tests=False, paid_model_enabled=False, mysql_fixture='internal/ragtest; only automatic rag_phase1_test_* databases' if use_mysql else None, race=a.race, log=log.name)
(out / (mode + '-summary.json')).write_text(json.dumps(summary, ensure_ascii=False, indent=2) + '\n')
print(json.dumps(summary, ensure_ascii=False, indent=2))
sys.exit(result.returncode)
