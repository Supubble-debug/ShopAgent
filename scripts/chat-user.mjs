import {AnswerDisplay, stableView} from './chat-answer-display.mjs';
import {RunOutputCursor} from './run-output-cursor.mjs';
// Ordinary-user terminal client. Uses the existing API; no model key is needed here.
import { createInterface } from 'node:readline';
import { MessageOutbox } from './chat-user-outbox.mjs';
import { fileURLToPath } from 'node:url';

const help = `ShopAgent 用户体验入口

运行：.local/tools/node/bin/node scripts/chat-user.mjs
检查连接（不调用模型）：追加 --check

直接输入购物问题，回车发送；同一次运行保留同一个会话。
/products [关键词]                浏览商品（不调用模型）
/add 商品ID [数量] [SKU_ID]        商品卡片加购（不调用模型）
/coupons                         查看可领券
/claim 优惠券ID                  领取指定券（不调用模型）
/mycoupons                       查看我的券及占用/释放状态
/discount                        查看当前购物车优惠试算
/cart                            查看购物车
/orders                          查看订单原价、优惠和应付
/checkout                        让 Agent 创建待支付订单
/pay 订单ID                      让 Agent 支付指定订单
/cancel 订单ID                   让 Agent 取消未支付订单
/retry   恢复上一条消息（沿用原编号，不重新执行业务）
/new     开始新会话（有待确认消息时先 /retry）
/help    查看说明
/exit    退出

默认登录 user 演示账号，可通过 SHOP_CHAT_USERNAME、SHOP_CHAT_PASSWORD 修改。
API 地址可通过 API_BASE_URL 修改，默认 http://127.0.0.1:8080/api/v1。
聊天会使用后端已配置的模型额度；加购、下单指令会修改该用户的实际数据。`;

if (process.argv.includes('--help')) {
  console.log(help);
  process.exit(0);
}

const base = (process.env.API_BASE_URL ?? 'http://127.0.0.1:8080/api/v1').replace(/\/$/, '');
let token = '';
let sessionId = '';
let outbox;
let activeAbort;
let activeRun;
let interrupted = false;

async function request(path, { method = 'GET', body } = {}) {
  const response = await fetch(base + path, {
    method,
    headers: {
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(body ? { 'Content-Type': 'application/json' } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(10_000),
  });
  const data = await response.json();
  if (!response.ok) throw new Error(data.message ?? `接口返回 HTTP ${response.status}`);
  return data;
}

function showDiscount(preview) {
  if (!preview || preview.status === 'unavailable') return console.log('优惠暂时无法查询，以实际订单金额为准。');
  console.log(`原价 ¥${preview.total_amount ?? '-'}；优惠 ¥${preview.discount_amount ?? '-'}；预计应付 ¥${preview.pay_amount ?? '-'}（以提交订单为准）`);
  for (const line of preview.lines ?? []) console.log(`  ${line.name} -¥${line.amount}`);
}

function showCoupons(items, { claimable = false } = {}) {
  if (!items?.length) return console.log('暂无优惠券。');
  for (const item of items) {
    const coupon = item.coupon ?? item;
    console.log(`\n[优惠券] ${coupon.name}；门槛 ¥${coupon.threshold_amount ?? '0.00'}；券 ID：${coupon.coupon_id}`);
    if (item.additional_saving !== undefined) console.log(`  领取后预计再省 ¥${item.additional_saving}`);
    if (item.status) console.log(`  状态：${item.status}${item.order_id ? `；关联订单：${item.order_id}` : ''}`);
    if ((claimable || item.claimable) && coupon.coupon_id) console.log(`  领取：/claim ${coupon.coupon_id}`);
  }
}

function showSavings(savings) {
  if (!savings) return;
  if (savings.status !== 'ok') return console.log('已加购；优惠暂时无法查询，可稍后输入 /discount。');
  console.log('\n[加购优惠提醒]');
  showDiscount(savings.preview);
  if (savings.claimable?.length) {
    showCoupons(savings.claimable, { claimable: true });
    console.log('候选券的额外节省不能相加；尚未自动领取。领取后，下单会自动择优使用已领适用券。');
  } else console.log('当前没有额外可领的适用优惠券。');
}

function showCart(cart) {
  if (!cart?.items?.length) console.log('\n购物车为空。');
  else {
    console.log('\n购物车：');
    for (const [index, item] of cart.items.entries()) {
      console.log(`${index + 1}. ${item.name}  ¥${item.price} × ${item.quantity} ${item.selected ? '[已选中]' : '[未选中]'}`);
      console.log(`   商品 ID：${item.productId}；购物车项 ID：${item.cartItemId}`);
    }
    console.log(`选中原价：¥${cart.summary?.totalAmount ?? '-'}\n`);
  }
  showSavings(cart?.savings);
}

function showOrders(orders) {
  if (!orders?.length) return console.log('\n暂无订单。');
  for (const order of orders) {
    console.log(`\n订单 ${order.order_id}  ${order.status}`);
    console.log(`原价 ¥${order.total_amount ?? '-'}；优惠 ¥${order.discount_amount ?? '-'}；应付 ¥${order.pay_amount}`);
    for (const item of order.items ?? []) console.log(`  ${item.name} × ${item.quantity}`);
    for (const line of order.discount_lines ?? []) console.log(`  ${line.name} -¥${line.amount}`);
  }
}

async function command(input) {
  const [name, ...args] = input.split(/\s+/);
  if (name === '/products') {
    const products = await request('/products?page=1&page_size=10&keyword=' + encodeURIComponent(args.join(' ')));
    if (!products.items?.length) console.log('未找到商品。');
    for (const p of products.items ?? []) console.log(`\n[商品] ${p.name} ¥${p.price}；商品 ID：${p.productId}\n  加购：/add ${p.productId}`);
  } else if (name === '/add') {
    const [id, rawQuantity = '1', sku] = args;
    if (!id || args.length > 3 || !/^[1-9][0-9]*$/.test(rawQuantity) || !Number.isSafeInteger(Number(rawQuantity)) || Number(rawQuantity) > 2147483647) throw new Error('用法：/add 商品ID [正整数数量] [SKU_ID]，数量范围 1..2147483647');
    // Explicit card action, like Android's HTTP button. Never auto-retry a POST.
    const cart = await request('/cart/items', { method: 'POST', body: { product_id: id, quantity: Number(rawQuantity), ...(sku ? { sku_id: sku } : {}) } });
    console.log('加购成功。');
    showCart(cart);
  } else if (name === '/coupons') showCoupons((await request('/coupons/available?page=1&page_size=20')).items, { claimable: true });
  else if (name === '/mycoupons') showCoupons((await request('/coupons/mine?page=1&page_size=20')).items);
  else if (name === '/claim') {
    if (args.length !== 1) throw new Error('用法：/claim 优惠券ID');
    const owned = await request('/coupons/' + encodeURIComponent(args[0]) + '/claim', { method: 'POST', body: {} });
    console.log('领取成功；下单自动选择适用的已领券。');
    showCoupons([owned]);
    try { showDiscount(await request('/cart/discount-preview')); }
    catch { console.log('领券已成功，优惠试算暂不可用；可稍后输入 /discount。'); }
  } else if (name === '/discount') showDiscount(await request('/cart/discount-preview'));
  else if (name === '/checkout') {
    if (args.length) throw new Error('用法：/checkout');
    await chat('帮我结算当前已选中的购物车商品，创建待支付订单，不要支付');
  } else if (name === '/pay' || name === '/cancel') {
    if (args.length !== 1) throw new Error(`用法：${name} 订单ID`);
    await chat(`${name === '/pay' ? '支付' : '取消'}订单 ${args[0]}`);
  } else console.log('未知命令，输入 /help 查看说明。');
}

async function chat(content, retry = false) {
  if (!retry && outbox.state.pending) throw new Error('上一条消息尚未确认，输入 /retry 恢复原编号；再次输入相同文字不会创建新消息。');
  if (!sessionId) {
    const session = await request('/agent/sessions', {
      method: 'POST', body: { title: '终端用户体验' },
    });
    sessionId = session.session_id;
    outbox.session(sessionId);
    console.log(`会话：${sessionId}`);
  }
  const record = retry ? outbox.retry() : outbox.begin(content);
  sessionId = record.session_id;
  content = record.content;
  console.log(`消息编号：${record.client_message_id}`);
  activeAbort = new AbortController();
  let ended = false;
  let runId = record.run_id || '';
  activeRun = runId;
  const display = new AnswerDisplay();
  let renderedBlocks = [];
  const cursor = new RunOutputCursor(record.last_seq ?? 0, runId);
  let streamError = '';
  let finalRunStatus = '';
  const productIds = new Set();
  function block(item) {
    if (!item) return;
    if (item.type === 'text') return; // text_delta is the sole body channel
    if (item.type==='product_card'&&item.product&&productIds.has(item.product.productId)) return;
    renderedBlocks.push(item);
    if (item.type === 'product_card' && item.product) {
      const p = item.product;
      if (productIds.has(p.productId)) return;
      productIds.add(p.productId);
      console.log(`\n[商品] ${p.name}  ¥${p.price}\n商品 ID：${p.productId}\n加购：/add ${p.productId}`);
    } else if (['cart_state', 'cart_summary'].includes(item.type) && item.cart) showCart(item.cart);
    else if (item.type === 'order_summary') showOrders(item.orders);
    else if (item.type === 'coupon_list') { console.log('\n[' + (item.title ?? '优惠券') + ']'); showCoupons(item.items); if (item.message) console.log(item.message); }
    else if (item.type === 'discount_preview') { console.log('\n[当前优惠试算]'); showDiscount(item.summary); if (item.message) console.log(item.message); }
    else if (item.type === 'warning') console.log(`\n[提示] ${item.message ?? ''}`);
  }
  function event(frame) {
    const data = frame.split('\n').filter(line => line.startsWith('data:'))
      .map(line => line.slice(5).trimStart()).join('\n');
    if (!data) return;
    const e = JSON.parse(data);
    const before = cursor.seq;
    if (!cursor.accept(e)) return;
    try {
      renderEvent(e);
      outbox.checkpoint(e);
    } catch (error) {
      cursor.seq = before;
      error.permanent = true; // A local apply/commit failure is not a network retry.
      throw error;
    }
  }
  function renderEvent(e) {
    if (e.run_id) {runId = e.run_id;activeRun=e.run_id;outbox.run(runId);}
    if (e.type === 'text_delta') display.append(e.delta ?? '');
    if (e.type === 'block_delta') block(e.block);
    if (e.type === 'content_delta') block(e.part);
    if (e.type === 'followups' && e.questions?.length) console.log(`\n可继续问：${e.questions.join(' / ')}`);
    if (e.type === 'duplicate_message' || (e.type === 'error' && e.code === 'duplicate_message')) console.log('\n[恢复] 找到原执行记录，沿用原消息编号，不重新执行。');
    else if (e.type === 'error') streamError = e.message ?? e.code ?? '请求失败';
    if (e.snapshot) {
      const snapshot = e.snapshot;
      const blocks = (snapshot.blocks ?? []).filter(item=>item.type!=='text');
      const changedBlocks=JSON.stringify(stableView(blocks))!==JSON.stringify(stableView(renderedBlocks));
      if (display.snapshot(snapshot.content ?? '',changedBlocks)) {
        productIds.clear();
        renderedBlocks=[];
        for (const item of blocks) block(item);
      }
    }
    if (e.type === 'message_end' || (e.type === 'snapshot' && e.run_status !== 'running')) {
      ended=true;
      finalRunStatus = e.run_status ?? '';
      const g=e.generation;
      const labels={success:'正常完整生成',fallback:'使用兜底提示',partial:'回答未完整生成，已保留正文',error:'主回答生成失败',not_attempted:'固定流程，未尝试主回答生成'};
      console.log('\n[生成状态] '+(g ? labels[g.generation_status]??g.generation_status : '历史未记录')+(e.run_status?'；运行：'+e.run_status:''));
      if(g?.fallback_reason) console.log('[原因] '+g.fallback_reason);
      if(g?.generation_status==='partial') console.log('[提示] 本次正文不完整，请勿视为完整回答。');
    }
  }
  try {
    console.log('\nAI 正在处理……');
    // Rebuild the saved answer before continuing after the durable cursor.
    for (const saved of record.events ?? []) renderEvent(saved);
    if (record.canceled && !ended) {
      const canceled = await request(`/agent/sessions/${sessionId}/messages:cancel`, {
        method: 'POST', body: {content: record.content, attachments: record.attachments, client_message_id: record.client_message_id},
      });
      runId = canceled.run_id; activeRun = runId; outbox.run(runId);
    }
    for (let attempt = 0; !ended; attempt++) {
      try {
        const path = runId ? `/agent/runs/${runId}/events?after_seq=${cursor.seq}` : `/agent/sessions/${sessionId}/messages:stream`;
        const response = await fetch(base + path, {
          method: runId ? 'GET' : 'POST',
          headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', Accept: 'text/event-stream' },
          ...(runId ? {} : {body: JSON.stringify({ content: record.content, attachments: record.attachments, client_message_id: record.client_message_id })}),
          signal: AbortSignal.any([activeAbort.signal, AbortSignal.timeout(360_000)]),
        });
        if (!response.ok) {
          const body = await response.json();
          const error = new Error(body.message ?? `聊天接口返回 HTTP ${response.status}`);
          error.permanent = response.status >= 400 && response.status < 500 && response.status !== 429;
          throw error;
        }
        const decoder = new TextDecoder();
        let buffer = '';
        try {
          for await (const bytes of response.body) {
            buffer += decoder.decode(bytes, {stream: true});
            const frames = buffer.split(/\r?\n\r?\n/);
            buffer = frames.pop() ?? '';
            for (const frame of frames) event(frame);
          }
          buffer += decoder.decode();
          if (buffer.trim()) event(buffer);
        } catch (error) {
          await response.body.cancel().catch(() => {});
          throw error;
        }
        if (!ended) throw new Error('回复连接中断');
      } catch (error) {
        if (activeAbort.signal.aborted || error.permanent || attempt >= 8) throw error;
        console.log('\n[恢复连接] 继续原执行');
        const delay = Math.min(10000, 500 * 2 ** attempt);
        await new Promise((resolve, reject) => {
          const timer = setTimeout(done, delay);
          function done() { activeAbort.signal.removeEventListener('abort', aborted); resolve(); }
          function aborted() { clearTimeout(timer); reject(new Error('已取消')); }
          activeAbort.signal.addEventListener('abort', aborted, {once:true});
        });
      }
    }
    if (!outbox.finish(finalRunStatus)) console.log('原任务尚未结束或状态未确认，编号已保留；稍后输入 /retry 查询同一任务。');
    if (streamError && finalRunStatus === 'failed') throw new Error(streamError);
  } finally {
    activeAbort = undefined;
    activeRun=undefined;
    console.log(runId ? `\n\n执行记录：${runId}\n` : '\n');
  }
}

let rl;
try {
  await request('/health');
  const login = await request('/auth/login', {
    method: 'POST',
    body: {
      username: process.env.SHOP_CHAT_USERNAME ?? 'user',
      password: process.env.SHOP_CHAT_PASSWORD ?? 'user123456',
    },
  });
  if (login.account.role !== 'user') throw new Error('请使用普通用户账号体验。');
  token = login.token;
  console.log(`已登录：${login.account.display_name}（普通用户）`);
  if (process.argv.includes('--check')) {
    const cart = await request('/cart');
    const coupons = await request('/coupons/available?page=1&page_size=20');
    const preview = await request('/cart/discount-preview');
    console.log(`连接正常，购物车 ${cart.items?.length ?? 0} 项，可领券 ${coupons.items?.length ?? 0} 种；优惠查询${preview.status === 'unavailable' ? '暂不可用' : '正常'}。未调用模型或执行业务写入。`);
  } else {
    outbox = new MessageOutbox(process.env.SHOP_CHAT_STATE_DIR ?? fileURLToPath(new URL('../.local/run/chat-user/', import.meta.url)), base, login.account.account_id ?? process.env.SHOP_CHAT_USERNAME ?? 'user');
    sessionId = outbox.state.session_id;
    if (sessionId) console.log('已恢复上一会话，输入 /new 开始新会话。');
    if (outbox.state.pending) console.log(`发现待确认消息 ${outbox.state.pending.client_message_id}；输入 /retry 恢复，内容和编号均已保存。`);
    console.log(help);
    rl = createInterface({ input: process.stdin, output: process.stdout, terminal: Boolean(process.stdin.isTTY) });
    rl.setPrompt('\n你：');
    rl.on('SIGINT', async () => {
      interrupted = true;
      outbox.cancel();
      activeAbort?.abort();
      const pending = outbox.state.pending;
      if (pending) await request(`/agent/sessions/${pending.session_id}/messages:cancel`, {method:'POST', body:pending}).catch(()=>{});
      rl.close();
    });
    if (process.stdin.isTTY) rl.prompt();
    for await (const line of rl) {
      const input = line.trim();
      if (!input) { if (process.stdin.isTTY) rl.prompt(); continue; }
      if (input === '/exit') break;
      try {
        if (input === '/help') console.log(help);
        else if (input === '/retry') await chat('', true);
        else if (input === '/new') { outbox.newSession();sessionId = ''; console.log('下条消息会开始新会话。'); }
        else if (input === '/cart') showCart(await request('/cart'));
        else if (input === '/orders') showOrders((await request('/orders?page=1&page_size=10')).items);
        else if (input.startsWith('/')) await command(input);
        else await chat(input);
      } catch (error) {
        if (!interrupted) console.error(`\n请求失败：${error.message}`);
      }
      if (interrupted) break;
      if (process.stdin.isTTY) rl.prompt();
    }
  }
} catch (error) {
  console.error(`无法连接用户端 API：${error.cause?.code ?? error.message}\n请确认项目已启动：bash scripts/dev.sh start`);
  process.exitCode = 1;
} finally {
  rl?.close();
  outbox?.close();
  if (token) await request('/auth/logout', { method: 'POST' }).catch(() => {});
}
