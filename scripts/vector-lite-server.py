#!/usr/bin/env python3
"""Local-only Milvus REST subset backed by real Milvus Lite 2.5.

This adapter is for the existing Go client's six endpoints, not a replacement
for Milvus Standalone's complete REST API. Embeddings are supplied by the Go API.
"""
import argparse
import hmac
import json
import logging
import signal
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from pymilvus import DataType, MilvusClient


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--data', required=True)
    parser.add_argument('--token-file', required=True)
    parser.add_argument('--port', type=int, default=19530)
    args = parser.parse_args()
    token = Path(args.token_file).read_text().strip()
    if not token:
        raise SystemExit('Missing local vector token')
    Path(args.data).parent.mkdir(parents=True, exist_ok=True)
    client = MilvusClient(args.data)
    lock = threading.RLock()

    def dispatch(path, body):
        if body.get('dbName') not in (None, '', 'default'):
            raise ValueError('Only the default database is supported locally')
        name = body['collectionName']
        operation = path.removeprefix('/v2/vectordb/')
        if operation == 'collections/create':
            if client.has_collection(name):
                info = client.describe_collection(name)
                fields = {f['name']: f for f in info['fields']}
                vector = fields[body['vectorFieldName']]
                if int(vector['params']['dim']) != int(body['dimension']):
                    raise ValueError('Existing vector dimension differs; use a new collection')
                if body['primaryFieldName'] not in fields:
                    raise ValueError('Existing primary field differs')
                return {}
            schema = client.create_schema(auto_id=False, enable_dynamic_field=True)
            schema.add_field(body['primaryFieldName'], DataType.VARCHAR,
                             is_primary=True, max_length=256)
            schema.add_field(body['vectorFieldName'], DataType.FLOAT_VECTOR,
                             dim=int(body['dimension']))
            indexes = client.prepare_index_params()
            indexes.add_index(field_name=body['vectorFieldName'], index_type='FLAT',
                              metric_type=body.get('metricType', 'COSINE'))
            client.create_collection(name, schema=schema, index_params=indexes,
                                     consistency_level='Strong')
            return {}
        if operation == 'collections/load':
            client.load_collection(name)
            return {}
        if operation == 'collections/describe':
            if not client.has_collection(name):
                raise ValueError('Collection is not initialized')
            info = client.describe_collection(name)
            fields = []
            indexes = []
            for field in info['fields']:
                is_vector = field['type'] == DataType.FLOAT_VECTOR
                fields.append({
                    'name': field['name'],
                    'type': 'FloatVector' if is_vector else 'VarChar',
                    'params': [{'key': k, 'value': str(v)}
                               for k, v in field.get('params', {}).items()],
                })
                if is_vector:
                    indexes.append({'fieldName': field['name'], 'metricType': 'COSINE'})
            state = client.get_load_state(name)['state']
            return {'load': str(state), 'fields': fields, 'indexes': indexes}
        if operation == 'collections/get_stats':
            client.flush(name)
            return {'rowCount': int(client.get_collection_stats(name)['row_count'])}
        if operation == 'entities/upsert':
            result = client.upsert(name, body['data'])
            logging.info('upsert collection=%s count=%s', name, len(body['data']))
            return {'upsertCount': result.get('upsert_count', len(body['data']))}
        if operation == 'entities/search':
            search = body.get('searchParams', {})
            hits = client.search(
                name, data=body['data'], anns_field=body.get('annsField', 'embedding'),
                limit=int(body.get('limit', 5)), output_fields=body.get('outputFields', []),
                search_params={'metric_type': search.get('metricType', 'COSINE'),
                               'params': search.get('params', {})},
                consistency_level='Strong',
            )
            if len(hits) != 1:
                raise ValueError('The local REST adapter accepts one search vector')
            logging.info('search collection=%s hits=%s', name, len(hits[0]))
            return [dict(hit.get('entity', {}), id=hit['id'], distance=float(hit['distance']))
                    for hit in hits[0]]
        raise ValueError('Unsupported local Milvus REST endpoint')

    class Handler(BaseHTTPRequestHandler):
        def reply(self, status, value):
            raw = json.dumps(value, ensure_ascii=False).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self):
            self.reply(200 if self.path == '/health' else 404,
                       {'status': 'ok', 'backend': 'milvus-lite-2.5.1'}
                       if self.path == '/health' else {'code': 1})

        def do_POST(self):
            if not hmac.compare_digest(self.headers.get('Authorization', ''), 'Bearer ' + token):
                self.reply(401, {'code': 1, 'message': 'Unauthorized'})
                return
            try:
                length = int(self.headers.get('Content-Length', '0'))
                if not 0 < length <= 4 * 1024 * 1024:
                    self.reply(413, {'code': 1, 'message': 'Invalid payload size'})
                    return
                body = json.loads(self.rfile.read(length))
                with lock:
                    result = dispatch(self.path, body)
                self.reply(200, {'code': 0, 'data': result})
            except Exception as error:
                logging.error('vector operation failed endpoint=%s type=%s',
                              self.path, type(error).__name__)
                self.reply(400, {'code': 1, 'message': 'Local vector operation failed'})

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(('127.0.0.1', args.port), Handler)
    server.daemon_threads = True

    def stop(*_):
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    logging.info('vector service ready port=%s backend=milvus-lite-2.5.1', args.port)
    try:
        server.serve_forever()
    finally:
        server.server_close()
        client.close()


if __name__ == '__main__':
    logging.basicConfig(level=logging.INFO, format='%(asctime)s %(message)s')
    main()
