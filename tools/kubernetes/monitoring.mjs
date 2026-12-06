import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { basename, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { localRequest } from './tls.mjs';

const errorExpr = 'sum(rate(shop_http_requests_total{route=~"/api/.*",status=~"5.."}[5m])) / clamp_min(sum(rate(shop_http_requests_total{route=~"/api/.*"}[5m])), 0.001) > 0.1';
export function testAlertRules(manifests) {
  const count = Number(process.env.MONITOR_TEST_ERROR_COUNT || 1);
  const hold = Number(process.env.MONITOR_TEST_HOLD_SECONDS || 15);
  assert.ok(Number.isInteger(count) && count >= 1 && count <= 10, 'Test error count must be 1..10');
  assert.ok(Number.isInteger(hold) && hold >= 1 && hold <= 30, 'Test alert hold must be 1..30 seconds');
  assert.ok(manifests.includes(errorExpr), 'Expected operational error expression');
  return manifests.replace(errorExpr, `sum(increase(shop_http_requests_total{route=~"/api/.*",status=~"5.."}[1m])) >= ${count}`)
    .replaceAll('for: 2m', `for: ${hold}s`).replaceAll('for: 1m', `for: ${hold}s`);
}

export async function verifyMonitoring({ k, json, sql, rollout, portForward, state, root, tls, ports }) {
  const api = await portForward('backend');
  const prom = await portForward('prometheus', 9090);
  const grafana = await portForward('grafana', 3000);
  const request = (origin, path) => fetch(`${origin}${path}`, { signal: AbortSignal.timeout(15000) });
  const gateway = tls ? () => localRequest('/api/themes', { ca: readFileSync(resolve(state, 'ca.crt')), ports }) : null;
  const query = async expr => {
    const response = await request(prom, `/api/v1/query?query=${encodeURIComponent(expr)}`);
    assert.equal(response.status, 200);
    const data = await response.json(); assert.equal(data.status, 'success'); return data.data.result;
  };
  const value = async expr => (await query(expr)).reduce((sum, item) => sum + Number(item.value[1]), 0);
  async function eventually(check, message, seconds = 120) {
    let last;
    for (let attempt = 0; attempt < seconds / 2; attempt++) {
      try { await check(); return; } catch (error) { last = error; }
      await delay(2000);
    }
    throw new Error(message, { cause: last });
  }
  const firing = async name => (await value(`ALERTS{alertname="${name}",alertstate="firing"}`)) > 0;
  const snapshots = {};
  const evidenceDir = resolve(root, '.cache/kubernetes-evidence');
  mkdirSync(evidenceDir, { recursive: true });
  const evidencePath = resolve(evidenceDir, `${basename(state)}.json`);
  async function snapshot(name) {
    snapshots[name] = { gatewayStatus: gateway ? (await gateway()).status : null, timestamp: new Date().toISOString(), requests: await query('shop_http_requests_total'), ready: await query('shop_database_ready'), alerts: await query('ALERTS'), scrapeDurationSeconds: await query('scrape_duration_seconds{job="api"}'), scrapeSamples: await query('scrape_samples_scraped{job="api"}') };
    writeFileSync(evidencePath, JSON.stringify(snapshots, null, 2));
  }
  await eventually(async () => {
    assert.equal(await value('up{job="api"}'), 1);
    assert.equal(await value('up{job="kube-state-metrics"}'), 1);
    assert.equal(await value('up{job="kubelet-cadvisor"}'), 1);
    assert.equal(await value('shop_database_ready'), 1);
    assert.ok((await query('container_memory_working_set_bytes{namespace="moodle-shop-local"}')).length);
    assert.ok((await query('container_cpu_usage_seconds_total{namespace="moodle-shop-local"}')).length);
    assert.ok((await query('kube_pod_container_status_restarts_total{namespace="moodle-shop-local"}')).length);
    assert.ok((await query('kube_pod_status_ready{namespace="moodle-shop-local",condition="true"}')).length);
    assert.ok((await query('kube_pod_container_resource_limits{namespace="moodle-shop-local",resource="memory"}')).length);
    assert.ok((await query('go_sql_open_connections')).length);
  }, 'Application, database pool, state and resource metrics did not arrive');
  if (gateway) await eventually(async () => {
    assert.equal((await gateway()).status,200);
    assert.ok(await value('up{job="envoy"}') >= 1);
    assert.ok((await query('envoy_http_downstream_rq_total{job="envoy"}')).length);
  }, 'Existing Envoy gateway metrics did not arrive');
  const dashboard = await (await request(grafana, '/api/dashboards/uid/shop-operations')).json();
  assert.equal(dashboard.dashboard.uid, 'shop-operations');
  const fixture = JSON.parse(readFileSync(resolve(root, 'contracts/theme/fixtures/valid/editor-export.json'), 'utf8'));
  const quote = value => `'${value.replaceAll("'", "''")}'`;
  const id = '9007199254740993';
  sql(`INSERT INTO themes (id,name,site,author,description,version,rules) VALUES (${id},${[fixture.name,fixture.site,fixture.author,fixture.description,fixture.version,JSON.stringify(fixture.rules)].map(quote).join(',')}) ON CONFLICT (id) DO NOTHING;`);
  const before = await value('sum(shop_http_requests_total{route="/api/themes",status="200"})');
  for (const path of ['/api/themes', `/api/themes/${id}`, `/api/themes/${id}/download`]) {
    const response = await request(api, path); assert.equal(response.status,200); await response.arrayBuffer();
  }
  const invalid = await request(api, '/api/themes?limit=0'); assert.equal(invalid.status,400); await invalid.arrayBuffer();
  await eventually(async () => {
    assert.ok(await value('sum(shop_http_requests_total{route="/api/themes",status="200"})') > before);
    assert.ok(await value('sum(shop_http_requests_total{route="/api/themes",status="400"})') >= 1);
    assert.ok(await value('sum(shop_http_request_duration_seconds_count{route="/api/themes/{id}/download"})') >= 1);
    assert.equal(await firing('ShopServingReplicasUnavailable'), false);
  }, 'Controlled fixture requests did not update metrics');
  await snapshot('normal');
  const podBefore = json(['get', 'pods', '-l', 'app=backend']).items[0];
  const restarts = podBefore.status.containerStatuses[0].restartCount;
  // This method is callable only from local.mjs's fresh, owned test cluster.
  // Keep the existing pod port-forward open: a Service no longer routes here
  // once readiness fails, while we need controlled 500s from the actual API.
  try {
    k(['scale', 'statefulset/db', '--replicas=0']);
    k(['wait', '--for=delete', 'pod/db-0', '--timeout=90s'], {timeout: 100000});
    const until = Date.now() + 90000;
    do {
      const response = await request(api, '/api/themes'); assert.equal(response.status,500); await response.arrayBuffer();
      if (await firing('ShopSustainedErrors') && await firing('ShopServingReplicasUnavailable') && await firing('ShopDatabaseNotReady')) break;
      await delay(2000);
    } while (Date.now() < until);
    for (const alert of ['ShopSustainedErrors','ShopServingReplicasUnavailable','ShopDatabaseNotReady']) assert.ok(await firing(alert), `${alert} must fire`);
    assert.equal(await value('shop_database_ready'),0);
    assert.equal(await value('up{job="api"}'),1, 'Unready API must remain scrapeable');
    if (gateway) await eventually(async () => {
      const { status } = await gateway();
      assert.ok(status >= 500 && status < 600, `Gateway database-outage status: ${status}`);
    }, 'Gateway must report a database-outage server error');
    assert.ok(await value('sum(shop_database_checks_total{result="failure"})') > 0);
    await snapshot('database-outage');
  } finally {
    k(['scale', 'statefulset/db', '--replicas=1']);
    rollout('statefulset/db');
  }
  await eventually(async () => {
    const response=await request(api,`/api/themes/${id}/download`); assert.equal(response.status,200); assert.deepEqual(await response.json(),fixture);
    assert.equal(await value('shop_database_ready'),1);
    for (const alert of ['ShopSustainedErrors','ShopServingReplicasUnavailable','ShopDatabaseNotReady']) assert.equal(await firing(alert),false, `${alert} must resolve`);
  }, 'Readiness, fixture and alert recovery did not converge', 180);
  const podAfter = json(['get', 'pods', '-l', 'app=backend']).items[0];
  assert.equal(podAfter.metadata.uid, podBefore.metadata.uid);
  assert.equal(podAfter.status.containerStatuses[0].restartCount,restarts);
  await snapshot('recovered');
  if (gateway) assert.equal((await gateway()).status,200);
  console.log('Monitoring smoke passed: provisioned dashboard, fixture 200/400, histogram, Go/DB pool and pod resource scrapes, isolated DB outage 500s, all three alerts firing and resolving; API did not restart.');
  console.log(`Measured scrape evidence (seconds/samples; diagnostic only): ${JSON.stringify(snapshots.recovered.scrapeDurationSeconds)} / ${JSON.stringify(snapshots.recovered.scrapeSamples)}`);
  console.log(`Normal/outage/recovery evidence retained at ${evidencePath}`);
}
