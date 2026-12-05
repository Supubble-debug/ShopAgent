#!/usr/bin/env python3
"""Offline provider doubles and automatically dropped local test databases only."""
import argparse, configparser, datetime, json, os, pathlib, subprocess, sys
root = pathlib.Path(__file__).resolve().parents[1]
p = argparse.ArgumentParser(description=__doc__)
p.add_argument('--mysql-option-file', type=pathlib.Path)
p.add_argument('--race', action='store_true')
p.add_argument('--full', action='store_true')
p.add_argument('--out', type=pathlib.Path, default=root / 'docs/validation/cart-target-resolution')
a = p.parse_args()
if a.full and a.mysql_option_file:
    p.error('--full is offline only; isolated MySQL uses the bounded regression matrix')
out = a.out.resolve()
out.mkdir(parents=True, exist_ok=True)
env = os.environ.copy()
for k in ('MYSQL_DSN', 'SHOPAGENT_RAG_TEST_DSN', 'DASHSCOPE_API_KEY', 'OPENAI_API_KEY', 'AI_API_KEY', 'SHOPAGENT_RAG_LIVE_REPORT', 'GENERATION_TEST_OUTPUT'):
    env.pop(k, None)
env.update(SHOPAGENT_RAG_LIVE='0', GOCACHE=str(root / '.local/cache/go-build'), GOMODCACHE=str(root / '.local/cache/go-mod'), GOTOOLCHAIN='local', GOFLAGS='-buildvcs=false', CGO_ENABLED='1' if a.race else '0', GOMAXPROCS='4')
if a.mysql_option_file:
    parser = configparser.ConfigParser(interpolation=None)
    if not parser.read(a.mysql_option_file):
        p.error('local test administrator option file missing')
    c = parser['client']
    user, password = c.get('user', ''), c.get('password', '')
    if not user or any(v in user for v in ':@/\n\r'):
        p.error('invalid administrator username')
    if c.get('socket'):
        transport = 'unix(' + c['socket'] + ')'
    else:
        host = c.get('host', '127.0.0.1')
        if host not in ('localhost', '127.0.0.1', '::1'):
            p.error('only local isolated test server supported')
        transport = 'tcp(' + host + ':' + str(c.getint('port', 3306)) + ')'
    env['SHOPAGENT_RAG_TEST_DSN'] = user + ':' + password + '@' + transport + '/rag_phase1_test_cart_target?parseTime=true&loc=Local'
mode = ('mysql' if a.mysql_option_file else 'offline') + ('-race' if a.race else '') + ('-full' if a.full else '')
env['CART_TARGET_REPORT_DIR'] = str(out / mode / 'runtime')
env['CART_SPEC_REPORT_DIR'] = str(out / mode / 'specification')
cmd = [str(root / '.local/tools/go/bin/go'), 'test', '-json', '-count=1', '-timeout=300s']
if a.race:
    cmd.append('-race')
if a.full:
    cmd.append('./...')
else:
    cmd += ['./src/agent', './src/httpapi', './src/store', '-run', 'TestCartSpecification|TestCartCatalog|TestCartTarget|TestFastCart|TestCartAddExplicit|TestCartSavingsFast|TestProductPreference|TestPreference|TestToolOperationIdentityAndConcurrent|TestToolOperationRollbackAndLostResponse|TestCoreOperationValidation']
log = out / (mode + '-tests.jsonl')
with log.open('w') as f:
    result = subprocess.run(cmd, cwd=root / 'backend', env=env, stdout=f, stderr=subprocess.STDOUT)
counts = dict(passed=0, skipped=0, failed=0)
failures = []
package_failures = []
for line in log.read_text().splitlines():
    try: row = json.loads(line)
    except json.JSONDecodeError: continue
    if not row.get('Test') and row.get('Action')=='fail': package_failures.append(row.get('Package'))
    if row.get('Test') and row.get('Action') in ('pass', 'skip', 'fail'):
        action = {'pass': 'passed', 'skip': 'skipped', 'fail': 'failed'}[row['Action']]
        counts[action] += 1
        if action == 'failed': failures.append(row['Test'])
summary = dict(mode=mode, recorded_at=datetime.datetime.now(datetime.timezone.utc).isoformat(), command=cmd, exit_code=result.returncode, tests_including_subtests=counts, failures=failures, package_failures=package_failures, business_dsn_available=False, real_model_calls=False, database='automatic rag_phase1_test_* only' if a.mysql_option_file else None, log=log.name)
(out / (mode + '-summary.json')).write_text(json.dumps(summary, ensure_ascii=False, indent=2) + '\n')
print(json.dumps(summary, ensure_ascii=False, indent=2))
sys.exit(result.returncode)
