#!/usr/bin/env python3
"""Real-engine protocol test. Synthetic vectors here are not memory-test data."""
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

root = Path(__file__).resolve().parent.parent
with tempfile.TemporaryDirectory(prefix='shopagent-vector-') as directory:
    directory = Path(directory)
    token = directory / 'token'
    token.write_text('protocol-test-token')
    with socket.socket() as reservation:
        reservation.bind(('127.0.0.1', 0))
        port = reservation.getsockname()[1]
    base = f'http://127.0.0.1:{port}'

    def request(operation, body, authorized=True):
        headers = {'Content-Type': 'application/json'}
        if authorized:
            headers['Authorization'] = 'Bearer protocol-test-token'
        req = urllib.request.Request(base + '/v2/vectordb/' + operation,
                                     data=json.dumps(body).encode(), headers=headers)
        with urllib.request.urlopen(req, timeout=15) as response:
            return json.load(response)['data']

    for restart in range(2):
        with (directory / f'run-{restart}.log').open('w') as log:
            process = subprocess.Popen([
                sys.executable, str(root / 'scripts/vector-lite-server.py'),
                '--data', str(directory / 'test.db'), '--token-file', str(token), '--port', str(port),
            ], stdout=log, stderr=log, env={**os.environ, 'OMP_NUM_THREADS': '2',
                                          'OPENBLAS_NUM_THREADS': '2', 'VECLIB_MAXIMUM_THREADS': '2'})
            try:
                for _ in range(100):
                    try:
                        with urllib.request.urlopen(base + '/health', timeout=1) as response:
                            assert json.load(response)['status'] == 'ok'
                        break
                    except (OSError, urllib.error.URLError):
                        if process.poll() is not None:
                            raise RuntimeError('Adapter startup failed: ' + (directory / f'run-{restart}.log').read_text()[-3000:])
                        time.sleep(0.1)
                else:
                    raise RuntimeError('Adapter startup timed out')
                create = {'collectionName': 'protocol_test', 'dimension': 3,
                          'primaryFieldName': 'chunk_id', 'vectorFieldName': 'embedding'}
                if restart == 0:
                    try:
                        request('collections/create', create, authorized=False)
                    except urllib.error.HTTPError as error:
                        assert error.code == 401
                    else:
                        raise AssertionError('Unauthenticated mutation accepted')
                    request('collections/create', create)
                    request('collections/create', create)
                    rows = [{'chunk_id': 'a', 'source': 'document-a', 'embedding': [1.0, 0.0, 0.0]},
                            {'chunk_id': 'b', 'source': 'document-b', 'embedding': [0.0, 1.0, 0.0]}]
                    request('entities/upsert', {'collectionName': 'protocol_test', 'data': rows})
                    request('entities/upsert', {'collectionName': 'protocol_test', 'data': rows[:1]})
                    try:
                        request('collections/create', dict(create, dimension=4))
                    except urllib.error.HTTPError as error:
                        assert error.code == 400
                    else:
                        raise AssertionError('Dimension mismatch accepted')
                request('collections/load', {'collectionName': 'protocol_test'})
                assert request('collections/get_stats', {'collectionName': 'protocol_test'})['rowCount'] == 2
                info = request('collections/describe', {'collectionName': 'protocol_test'})
                assert next(f for f in info['fields'] if f['type'] == 'FloatVector')['params'] == [{'key': 'dim', 'value': '3'}]
                hits = request('entities/search', {'collectionName': 'protocol_test',
                    'data': [[1.0, 0.0, 0.0]], 'limit': 1, 'annsField': 'embedding',
                    'searchParams': {'metricType': 'COSINE'}, 'outputFields': ['chunk_id', 'source']})
                assert len(hits) == 1 and hits[0]['chunk_id'] == 'a' and hits[0]['distance'] > 0.999
            finally:
                process.terminate()
                try:
                    process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
print('PASS: authorization, six REST operations, idempotent upsert, dimension guard, cosine TopK and persistence after restart')
