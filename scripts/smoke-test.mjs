// Integration check for the local stack. Uses an isolated temporary user.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { existsSync } from 'node:fs';

const base = 'http://127.0.0.1:5173/api/v1';
async function request(path, { token, method = 'GET', body, raw = false } = {}) {
  const headers = token ? { Authorization: `Bearer ${token}` } : {};
  if (body && !(body instanceof FormData)) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }
  const response = await fetch(base + path, { method, headers, body, signal: AbortSignal.timeout(90_000) });
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${await response.text()}`);
  return raw ? response : response.json();
}
const pass = message => console.log(`PASS ${message}`);
assert.equal((await request('/health')).status, 'ok');
pass('前端代理与后端健康检查');

const sessions = [];
let user;
let orders = [];
try {
  for (const role of ['admin', 'merchant', 'user']) {
    const session = await request('/auth/login', {
      method: 'POST', body: { username: role, password: `${role}123456` },
    });
    sessions.push(session);
    assert.equal(session.account.role, role);
    pass(`${role} 演示账号登录`);
  }
  const admin = sessions[0].token;
  const products = await request('/products?page_size=5');
  assert.ok(products.total > 0 && products.items.length > 0);
  assert.ok(products.total >= products.items.length);
  const product = products.items.find(item => item.stockStatus === 'in_stock') ?? products.items[0];
  const matching = await request(`/products?keyword=${encodeURIComponent(product.name)}`);
  assert.ok(matching.total > 0 && matching.items.some(item => item.productId === product.productId));
  pass(`读取商品（共 ${products.total} 件）`);
  await request('/admin/prompts', { token: admin });
  await request('/merchant/orders', { token: sessions[1].token });
  pass('管理员 Prompt 列表及商家订单列表');

  const configs = await request('/admin/configs?page_size=200', { token: admin });
  const vector = configs.items.find(item => item.config_key === 'vector.enabled');
  const expectedVector = existsSync(new URL('../.local/data/vector-local/enabled', import.meta.url)) ? 'true' : 'false';
  assert.equal(vector?.config_value, expectedVector);
  await request('/admin/configs/vector.enabled', {
    token: admin, method: 'PATCH',
    body: { value: vector.config_value, value_type: vector.value_type, description: vector.description, is_secret: false },
  });
  const configResponse = await fetch('http://127.0.0.1:8848/nacos/v1/cs/configs?dataId=xzxg-shop-infra-config.json&group=XZXG_SHOP');
  assert.ok(configResponse.ok);
  const persisted = await configResponse.json();
  assert.equal(persisted.configs.find(item => item.config_key === 'vector.enabled').config_value, expectedVector);
  pass('低内存配置及 Nacos 持久保存');

  user = await request('/auth/register', {
    method: 'POST', body: { username: `smoke_${Date.now()}`, password: randomUUID(), display_name: '本地环境验收' },
  });
  const token = user.token;
  const cart = await request('/cart/items', { token, method: 'POST', body: { product_id: product.productId, quantity: 1 } });
  assert.ok(cart.items.length > 0);
  orders = (await request('/orders:checkout', { token, method: 'POST', body: {} })).items;
  assert.ok(orders.length > 0);
  for (const order of orders) {
    await request(`/orders/${order.order_id}:cancel`, { token, method: 'POST', body: { reason: '本地验收后取消，释放库存' } });
  }
  orders = [];
  pass('注册、加购、创建订单及取消恢复库存');

  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/h9sAAAAASUVORK5CYII=', 'base64');
  const form = new FormData();
  form.set('file', new Blob([png], { type: 'image/png' }), 'local-smoke.png');
  const uploaded = await request('/files', { token, method: 'POST', body: form });
  const downloaded = await request(`/files/${uploaded.file.file_id}`, { token, raw: true });
  assert.deepEqual(Buffer.from(await downloaded.arrayBuffer()), png);
  pass('MinIO 图片上传及鉴权下载，字节一致');

  const session = await request('/agent/sessions', { token, method: 'POST', body: { title: '本地环境验收' } });
  const response = await request(`/agent/sessions/${session.session_id}/messages:stream`, {
    token, method: 'POST', raw: true, body: { content: '推荐一双运动鞋', client_message_id: randomUUID() },
  });
  const events = await response.text();
  assert.ok(events.includes('message_end'), '导购流必须正常结束');
  assert.ok(!events.includes('event: error'), '导购流不可返回错误');
  pass('导购 SSE 响应完成（无密钥时使用本地规则）');
} finally {
  if (user) {
    for (const order of orders) {
      await request(`/orders/${order.order_id}:cancel`, { token: user.token, method: 'POST', body: { reason: '验收清理' } }).catch(() => {});
    }
    await request('/account', { token: user.token, method: 'DELETE' });
    pass('临时验收账号已注销');
  }
  for (const session of sessions) await request('/auth/logout', { token: session.token, method: 'POST', body: {} });
}
console.log('本地环境验收通过。真实模型、向量检索和在线语音需另行配置及验证。');
