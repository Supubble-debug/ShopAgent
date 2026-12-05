#!/usr/bin/env python3
"""Offline capacity benchmark: generated vectors, no corpus or cloud API calls."""
import concurrent.futures
import json
import os
import secrets
import socket
import subprocess
import sys
import threading
import time
import urllib.request
from pathlib import Path

import numpy as np

root = Path(__file__).resolve().parent.parent
data = root / '.local/data/vector-capacity-test'
data.mkdir(parents=True, exist_ok=True)
token_file = data / 'token'
if not token_file.exists():
    with os.fdopen(os.open(token_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'w') as f:
        f.write(secrets.token_hex(32))
token = token_file.read_text().strip()
report = {'mode': 'offline generated-vector capacity test; NOT real corpus RAG',
          'backend': 'Milvus Lite 2.5.1 + local REST adapter', 'dimension': 1024,
          'counts': {'products': 301, 'knowledge': 1976}, 'samples': [], 'searches': 0}
phase = 'baseline'
process = None
monitoring = False

with socket.socket() as check:
    check.settimeout(1)
    if check.connect_ex(('127.0.0.1', 19530)) == 0:
        raise SystemExit('Port 19530 is already in use; stop the vector service before this offline test')


def sample():
    current_phase = phase
    rows = [list(map(int, line.split())) for line in subprocess.check_output(
        ['ps', '-axo', 'pid=,ppid=,rss='], text=True).splitlines() if line.strip()]
    roots = {}
    for name in ('mysql', 'minio', 'nacos', 'api', 'frontend'):
        try:
            roots[name] = int((root / f'.local/run/{name}.pid').read_text().strip())
        except OSError:
            pass
    if process is not None:
        roots['vector'] = process.pid
    memory = {}
    for name, pid in roots.items():
        included = {pid}
        for _ in range(10):
            included.update(p for p, parent, rss in rows if parent in included)
        memory[name] = sum(rss for p, parent, rss in rows if p in included) / 1024
    pressure = subprocess.check_output(['/usr/bin/memory_pressure', '-Q'], text=True).strip()
    swap = subprocess.check_output(['/usr/sbin/sysctl', 'vm.swapusage'], text=True).strip()
    report['samples'].append({'phase': current_phase, 'rss_mib': memory,
                             'total_rss_mib': sum(memory.values()), 'pressure': pressure, 'swap': swap})


def request(operation, body):
    req = urllib.request.Request('http://127.0.0.1:19530/v2/vectordb/' + operation,
                                 data=json.dumps(body).encode(), headers={
                                     'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token})
    with urllib.request.urlopen(req, timeout=15) as response:
        return json.load(response)['data']


def monitor():
    while monitoring:
        sample()
        time.sleep(0.5)


try:
    for _ in range(3):
        sample()
        time.sleep(1)
    phase = 'empty_vector'
    with (data / 'server.log').open('w') as log:
        process = subprocess.Popen([sys.executable, str(root / 'scripts/vector-lite-server.py'),
            '--data', str(data / 'capacity.db'), '--token-file', str(token_file)], stdout=log, stderr=log,
            env={**os.environ, 'OMP_NUM_THREADS': '2', 'OPENBLAS_NUM_THREADS': '2',
                 'VECLIB_MAXIMUM_THREADS': '2'})
        for _ in range(100):
            try:
                with urllib.request.urlopen('http://127.0.0.1:19530/health', timeout=1) as response:
                    json.load(response)
                break
            except OSError:
                if process.poll() is not None:
                    raise RuntimeError('Local capacity service failed to start')
                time.sleep(0.1)
        else:
            raise RuntimeError('Local capacity service startup timed out')
        monitoring = True
        worker = threading.Thread(target=monitor)
        worker.start()
        time.sleep(3)
        phase = 'indexing'
        random = np.random.default_rng(42)
        first_query = None
        for kind, count in report['counts'].items():
            name = 'capacity_' + kind
            request('collections/create', {'collectionName': name, 'dimension': 1024,
                'primaryFieldName': 'id', 'vectorFieldName': 'embedding', 'metricType': 'COSINE'})
            for start in range(0, count, 10):
                vectors = random.standard_normal((min(10, count - start), 1024)).astype(np.float32)
                vectors /= np.linalg.norm(vectors, axis=1, keepdims=True)
                if kind == 'knowledge' and first_query is None:
                    first_query = vectors[0].tolist()
                request('entities/upsert', {'collectionName': name, 'data': [
                    {'id': f'{kind}_{start + index}', 'source': f'generated_{start + index}',
                     'source_type': kind, 'quality_score': 0.8, 'embedding': vector.tolist()}
                    for index, vector in enumerate(vectors)]})
            request('collections/load', {'collectionName': name})
            assert request('collections/get_stats', {'collectionName': name})['rowCount'] == count
        phase = 'idle_loaded'
        time.sleep(4)

        def search():
            hits = request('entities/search', {'collectionName': 'capacity_knowledge',
                'data': [first_query], 'limit': 40, 'annsField': 'embedding',
                'searchParams': {'metricType': 'COSINE'}, 'outputFields': ['id', 'source']})
            assert len(hits) == 40 and hits[0]['id'] == 'knowledge_0'
            return 1

        phase = 'sequential'
        for _ in range(10):
            report['searches'] += search()
            time.sleep(0.1)
        phase = 'concurrent_3'

        def repeated_search():
            done = 0
            for _ in range(20):
                done += search()
                time.sleep(0.1)
            return done

        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
            report['searches'] += sum(pool.map(lambda _: repeated_search(), range(3)))
        phase = 'idle_after'
        time.sleep(4)
        report['status'] = 'passed'
finally:
    monitoring = False
    if 'worker' in globals():
        worker.join()
    if process is not None:
        process.terminate()
        process.wait(timeout=20)
    report['phases'] = {}
    for label in dict.fromkeys(s['phase'] for s in report['samples']):
        samples = [s for s in report['samples'] if s['phase'] == label]
        report['phases'][label] = {'samples': len(samples),
            'mean_total_rss_mib': sum(s['total_rss_mib'] for s in samples) / len(samples),
            'max_total_rss_mib': max(s['total_rss_mib'] for s in samples),
            'max_vector_tree_rss_mib': max(s['rss_mib'].get('vector', 0) for s in samples),
            'swap_last': samples[-1]['swap']}
    out = root / 'outputs/vector-memory-20261106'
    out.mkdir(parents=True, exist_ok=True)
    (out / 'capacity-report.json').write_text(json.dumps(report, ensure_ascii=False, indent=2))
    print(json.dumps({'status': report.get('status', 'failed'), 'searches': report['searches'],
                      'phases': report['phases']}, ensure_ascii=False, indent=2))
