// Real cloud embeddings + Milvus Lite; measures process trees, not just Python.
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { readFile, writeFile, mkdir, unlink } from 'node:fs/promises';
import path from 'node:path';
import { root, marker, exists, api, login } from './vector-local.mjs';

const exec = promisify(execFile);
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const reportDir = path.join(root, 'outputs/vector-memory-20261106');
const names = ['mysql', 'minio', 'nacos', 'api', 'frontend', 'vector'];
const queries = ['跑鞋选购指南', '敏感肌面霜选购', '笔记本电脑办公选购', '夏天通勤轻便透气的鞋'];
const report = { backend: 'Milvus Lite 2.5.1 + local REST adapter',
  embedding: 'cloud API, actual configured model', started_at: new Date().toISOString(),
  limitations: ['Small existing dataset; single Mac; 2-second sampled RSS, not peak physical footprint',
    'Does not measure Docker VM, etcd or Milvus Standalone; no local embedding model or image vectors'],
  samples: [], requests: [], phases: {}, status: 'running' };
let phase = 'baseline';
let monitoring = false;
let monitorTask;

async function run(file, args) {
  const { stdout } = await exec(file, args, { cwd: root, maxBuffer: 4 * 1024 * 1024 });
  return stdout;
}

async function sample() {
  const samplePhase = phase;
  const processes = (await run('ps', ['-axo', 'pid=,ppid=,rss='])).trim().split('\n').map(line => {
    const [pid, ppid, rss] = line.trim().split(/\s+/).map(Number);
    return { pid, ppid, rss };
  });
  const services = {};
  for (const name of names) {
    let pid;
    try { pid = Number((await readFile(path.join(root, '.local/run', name + '.pid'), 'utf8')).trim()); }
    catch { services[name] = 0; continue; }
    const selected = new Set([pid]);
    for (let iteration = 0; iteration < 10; iteration++) {
      for (const process of processes) if (selected.has(process.ppid)) selected.add(process.pid);
    }
    services[name] = processes.filter(process => selected.has(process.pid))
      .reduce((total, process) => total + process.rss, 0) / 1024;
  }
  const pressure = await run('/usr/bin/memory_pressure', ['-Q']);
  const swap = await run('/usr/sbin/sysctl', ['vm.swapusage']);
  const used = swap.match(/used\s*=\s*([\d.]+)([MG])/);
  const entry = { at: new Date().toISOString(), phase: samplePhase, services_rss_mib: services,
    total_service_rss_mib: Object.values(services).reduce((a, b) => a + b, 0),
    system_free_percent: Number(pressure.match(/free percentage:\s*(\d+)%/)?.[1] ?? NaN),
    swap_used_mib: used ? Number(used[1]) * (used[2] === 'G' ? 1024 : 1) : null };
  report.samples.push(entry);
  return entry;
}

async function recall(token, query, expectVector) {
  const started = performance.now();
  const result = await api('/eval/rag', { token, body: { query, top_k: 5 } });
  const entry = { phase, query, elapsed_ms: Math.round(performance.now() - started),
    execution_status: result.execution_status, vector: result.channels?.vector,
    items: result.items?.length ?? 0, chunk_ids: (result.items ?? []).map(item => item.chunk_id) };
  report.requests.push(entry);
  if (expectVector && result.channels?.vector?.status !== 'ok') {
    throw new Error('Vector recall did not execute successfully');
  }
  return entry;
}

function summarize() {
  for (const name of new Set(report.samples.map(s => s.phase))) {
    const samples = report.samples.filter(s => s.phase === name);
    report.phases[name] = {
      samples: samples.length,
      mean_service_rss_mib: samples.reduce((n, s) => n + s.total_service_rss_mib, 0) / samples.length,
      max_service_rss_mib: Math.max(...samples.map(s => s.total_service_rss_mib)),
      max_vector_tree_rss_mib: Math.max(...samples.map(s => s.services_rss_mib.vector)),
      min_system_free_percent: Math.min(...samples.map(s => s.system_free_percent)),
      max_swap_used_mib: Math.max(...samples.map(s => s.swap_used_mib ?? 0)),
    };
  }
}

await mkdir(reportDir, { recursive: true });
try {
  if (await exists(marker)) throw new Error('Disable local vectors before measuring the baseline');
  let token = await login();
  const before = await api('/admin/vector/status', { token });
  if (before.enabled) throw new Error('Baseline requires vector.enabled=false');
  const counts = await run(path.join(root, '.local/tools/mysql/bin/mysql'), [
    '--defaults-extra-file=' + path.join(root, '.local/mysql-client.cnf'), '-N', 'xzxg_shop', '-e',
    `SELECT JSON_OBJECT('products', (SELECT COUNT(DISTINCT p.product_id) FROM products p JOIN merchants m ON m.merchant_id=p.merchant_id WHERE p.status='active' AND m.status='active'), 'knowledge', (SELECT COUNT(*) FROM knowledge_chunks));`,
  ]);
  report.expected_rows = JSON.parse(counts.trim());
  console.log('采样：关键词检索基线');
  await sample();
  for (const query of queries) { await recall(token, query, false); await sample(); }
  monitoring = true;
  monitorTask = (async () => {
    while (monitoring) { await sample(); await sleep(2000); }
  })();
  phase = 'indexing';
  console.log('启用本地向量并建立真实文本索引……');
  console.log((await run(process.execPath, ['scripts/vector-local.mjs', 'enable'])).trim());
  console.log((await run('/bin/bash', ['scripts/dev.sh', 'restart'])).trim());
  token = await login();
  let status;
  for (let attempt = 0; attempt < 150; attempt++) {
    status = await api('/admin/vector/status', { token });
    if (!status.enabled) throw new Error('Vector client stayed disabled after restart');
    if (status.ready) break;
    if (attempt % 10 === 0) console.log('索引初始化中，已写入：',
      status.collections?.map(c => ({ name: c.name, rows: c.row_count })));
    await sleep(2000);
  }
  if (!status?.ready) throw new Error('Vector index did not become ready');
  for (const kind of ['products', 'knowledge']) {
    const collection = status.collections?.find(collection => collection.kind === kind);
    if (collection?.row_count !== report.expected_rows[kind]) {
      throw new Error(`Incomplete ${kind} index`);
    }
  }
  report.vector_status = status;
  phase = 'idle_ready';
  console.log('索引就绪，采样空闲内存');
  await sleep(8000);
  phase = 'sequential';
  console.log('验证串行向量召回');
  for (const query of queries) { await recall(token, query, true); await sample(); }
  phase = 'concurrent_3';
  console.log('验证 3 路短时并发向量召回');
  for (let round = 0; round < 4; round++) {
    await Promise.all(queries.slice(0, 3).map(query => recall(token, query, true)));
    await sample();
    await sleep(1000);
  }
  const successful = report.requests.filter(request => request.vector?.status === 'ok');
  if (!successful.some(request => request.vector.count > 0)) throw new Error('All vector searches returned zero candidates');
  report.product_search = await api('/eval/products', { token, body: {
    query: '运动鞋', limit: 5, rerank_model_enabled: false, llm_filter_enabled: false,
  } });
  phase = 'idle_after';
  await sleep(8000);
  await sample();
  report.status = 'passed';
  report.vector_recall_requests = successful.length;
  report.completed_at = new Date().toISOString();
  console.log('真实向量召回通过：', successful.length, '次；本地文本向量保持启用。');
} catch (error) {
  report.status = 'failed';
  report.error = error.message;
  if (await exists(marker)) {
    // Bring up the base stack first if the optional vector process failed at startup.
    await unlink(marker);
    try {
      await run('/bin/bash', ['scripts/dev.sh', 'restart']);
      await run(process.execPath, ['scripts/vector-local.mjs', 'disable']);
      await run('/bin/bash', ['scripts/dev.sh', 'restart']);
      report.rolled_back = true;
    } catch { report.rolled_back = false; }
  }
  process.exitCode = 1;
  console.error(error.message);
} finally {
  monitoring = false;
  if (monitorTask) await monitorTask;
  summarize();
  await writeFile(path.join(reportDir, 'report.json'), JSON.stringify(report, null, 2));
  console.log(JSON.stringify({ status: report.status, phases: report.phases,
    report: path.join(reportDir, 'report.json') }, null, 2));
}
