// Project-local vector configuration; never prints or embeds provider credentials.
import { mkdir, readFile, writeFile, access, unlink } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
export const data = path.join(root, '.local/data/vector-local');
export const marker = path.join(data, 'enabled');
const backup = path.join(data, 'config-before-enable.json');
const base = 'http://127.0.0.1:8080/api/v1';

export async function exists(file) {
  try { await access(file); return true; } catch { return false; }
}

export async function api(endpoint, { token, body, method } = {}) {
  const response = await fetch(base + endpoint, {
    method: method ?? (body ? 'POST' : 'GET'),
    headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(body ? { 'Content-Type': 'application/json' } : {}) },
    body: body ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(60000),
  });
  if (!response.ok) throw new Error(`Local API ${endpoint}: HTTP ${response.status}`);
  return response.json();
}

export async function login() {
  return (await api('/auth/login', { body: {
    username: process.env.SHOP_ADMIN_USERNAME ?? 'admin',
    password: process.env.SHOP_ADMIN_PASSWORD ?? 'admin123456',
  } })).token;
}

async function configs() {
  const map = new Map();
  for (const id of ['app', 'infra']) {
    const url = 'http://127.0.0.1:8848/nacos/v1/cs/configs?' + new URLSearchParams({
      dataId: `xzxg-shop-${id}-config.json`, group: 'XZXG_SHOP',
    });
    const response = await fetch(url, { signal: AbortSignal.timeout(10000) });
    if (!response.ok) throw new Error(`Cannot read local Nacos ${id} settings`);
    for (const item of (await response.json()).configs ?? []) map.set(item.config_key, item);
  }
  return map;
}

async function patch(token, key, item) {
  const result = await api('/admin/configs/' + key, { token, method: 'PATCH', body: {
    value: item.config_value, value_type: item.value_type ?? 'string',
    description: item.description ?? '', is_secret: Boolean(item.is_secret),
  } });
  // Nacos acknowledges a publish before every read cache has refreshed. The API
  // republishes the full document, so wait before the next key to prevent loss.
  for (let attempt = 0; attempt < 40; attempt++) {
    const current = await configs();
    if (current.get(key)?.config_value === item.config_value) return result;
    await new Promise(resolve => setTimeout(resolve, 250));
  }
  throw new Error(`Nacos did not persist ${key}`);
}

async function enable() {
  if (await exists(marker)) { console.log('本地向量方案已启用。'); return; }
  const map = await configs();
  const key = map.get('embedding.api_key')?.config_value || map.get('ai.api_key')?.config_value
    || map.get('ai.qwen.api_key')?.config_value || process.env.DASHSCOPE_API_KEY;
  if (!key) throw new Error('No configured embedding credential');
  await mkdir(data, { recursive: true, mode: 0o700 });
  const tokenFile = path.join(data, 'token');
  if (!await exists(tokenFile)) await writeFile(tokenFile, randomBytes(32).toString('hex'), { mode: 0o600 });
  const values = {
    'vector.enabled': { config_value: 'true', value_type: 'bool' },
    'milvus.address': { config_value: 'http://127.0.0.1:19530' },
    'milvus.token': { config_value: (await readFile(tokenFile, 'utf8')).trim(), is_secret: true },
    'embedding.api_key': { config_value: key, is_secret: true },
  };
  const previous = Object.fromEntries(Object.keys(values).map(name => [name,
    map.get(name) ?? { config_value: '', value_type: 'string', is_secret: values[name].is_secret }]));
  await writeFile(backup, JSON.stringify(previous, null, 2), { mode: 0o600 });
  const token = await login();
  try {
    for (const [name, value] of Object.entries(values)) await patch(token, name, { ...map.get(name), ...value });
    const persisted = await configs();
    if (Object.entries(values).some(([name, value]) => persisted.get(name)?.config_value !== value.config_value)) {
      throw new Error('Vector settings were overwritten during publication');
    }
    await writeFile(marker, 'milvus-lite-2.5.1\n', { mode: 0o600 });
  } catch (error) {
    for (const [name, value] of Object.entries(previous)) await patch(token, name, value);
    throw error;
  }
  console.log('已保存原配置，启用本地文本向量；需重启后端以创建客户端并初始化索引。');
}

async function disable() {
  if (!await exists(backup)) throw new Error('No saved vector configuration to restore');
  const previous = JSON.parse(await readFile(backup, 'utf8'));
  const token = await login();
  for (const [name, value] of Object.entries(previous)) await patch(token, name, value);
  if (await exists(marker)) await unlink(marker);
  console.log('已恢复启用前配置；重启后端后生效，向量数据保留。');
}

async function probe() {
  const map = await configs();
  const key = map.get('embedding.api_key')?.config_value || map.get('ai.api_key')?.config_value
    || map.get('ai.qwen.api_key')?.config_value || process.env.DASHSCOPE_API_KEY;
  if (!key) throw new Error('No configured embedding credential');
  const model = map.get('embedding.model')?.config_value ?? 'text-embedding-v4';
  const url = map.get('embedding.base_url')?.config_value ?? 'https://dashscope.aliyuncs.com/compatible-mode/v1';
  const response = await fetch(url.replace(/\/$/, '') + '/embeddings', {
    method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + key },
    body: JSON.stringify({ model, input: ['向量检索内存测试'] }), signal: AbortSignal.timeout(30000),
  });
  const result = await response.json();
  if (!response.ok || !result.data?.[0]?.embedding?.length) throw new Error(`Embedding probe HTTP ${response.status}`);
  console.log(JSON.stringify({ model, dimension: result.data[0].embedding.length, usage: result.usage }));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const command = process.argv[2];
  try {
    if (command === 'enable') await enable();
    else if (command === 'disable') await disable();
    else if (command === 'probe') await probe();
    else if (command === 'status') console.log(JSON.stringify(await api('/admin/vector/status', { token: await login() }), null, 2));
    else throw new Error('Usage: vector-local.mjs enable|disable|probe|status');
  } catch (error) { console.error(error.message); process.exitCode = 1; }
}
