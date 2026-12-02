import assert from 'node:assert/strict';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import http from 'node:http';
import https from 'node:https';
import { createServer } from 'node:net';
import { setTimeout as delay } from 'node:timers/promises';

export const gatewayVersion = 'v1.10.0';

export async function freeLoopbackPort() {
  const server = createServer();
  await new Promise((done, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', done); });
  const port = server.address().port;
  await new Promise((done, reject) => server.close(error => error ? reject(error) : done()));
  return port;
}

export function prepareTLS({ run, k, state }) {
  // This only runs against a kind cluster owned by local.mjs, never user context.
  k(['-n', 'envoy-gateway-system', 'apply', '--server-side', '-f', `https://github.com/envoyproxy/gateway/releases/download/${gatewayVersion}/install.yaml`], { timeout: 180_000 });
  k(['wait', '--for=condition=Established', 'crd/gateways.gateway.networking.k8s.io', 'crd/httproutes.gateway.networking.k8s.io', 'crd/envoyproxies.gateway.envoyproxy.io', '--timeout=120s'], { timeout: 130_000 });
  k(['-n', 'envoy-gateway-system', 'rollout', 'status', 'deployment/envoy-gateway', '--timeout=240s'], { timeout: 250_000 });
  const file = name => resolve(state, name);
  const openssl = process.env.OPENSSL_BIN || 'openssl';
  if (!existsSync(file('ca.crt'))) {
    run(openssl, ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '30', '-subj', '/CN=Moodle Shop Local Test CA',
      '-addext', 'basicConstraints=critical,CA:TRUE', '-addext', 'keyUsage=critical,keyCertSign,cRLSign', '-keyout', file('ca.key'), '-out', file('ca.crt')]);
  }
  // Short-lived leaf is renewed on each up; CA trust stays stable until down.
  run(openssl, ['req', '-new', '-newkey', 'rsa:2048', '-nodes', '-subj', '/CN=moodle-shop.test', '-keyout', file('tls.key'), '-out', file('tls.csr')]);
  writeFileSync(file('extensions.cnf'), 'subjectAltName=DNS:moodle-shop.test\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\n');
  run(openssl, ['x509', '-req', '-in', file('tls.csr'), '-CA', file('ca.crt'), '-CAkey', file('ca.key'), '-CAcreateserial', '-days', '7', '-extfile', file('extensions.cnf'), '-out', file('tls.crt')]);
  const secret = k(['create', 'secret', 'tls', 'shop-tls', `--cert=${file('tls.crt')}`, `--key=${file('tls.key')}`, '--dry-run=client', '-o', 'json'], { capture: true });
  k(['apply', '-f', '-'], { input: secret });
}

// Keep URL hostname/SNI and certificate verification intact; only DNS is local.
export function localRequest(path, { ca, secure = true, headers = {}, method = 'GET', ports = { http: 8080, https: 8443 } } = {}) {
  return new Promise((done, reject) => {
    const request = (secure ? https : http).request({
      hostname: 'moodle-shop.test', port: secure ? ports.https : ports.http, path, method, ca,
      lookup: (_host, options, callback) => options.all
        ? callback(null, [{ address: '127.0.0.1', family: 4 }])
        : callback(null, '127.0.0.1', 4),
      headers: { Accept: 'text/html', ...headers }, agent: false,
    }, response => {
      const chunks = [];
      response.on('data', chunk => chunks.push(chunk));
      response.on('error', reject);
      response.on('end', () => done({ status: response.statusCode, headers: response.headers, bytes: Buffer.concat(chunks) }));
    });
    request.setTimeout(5000, () => request.destroy(new Error('HTTPS smoke request timed out')));
    request.on('error', reject);
    request.end();
  });
}

export async function verifyTLS({ k, json, sql, rollout, state, root, ports, directOrigin }) {
  const ca = readFileSync(resolve(state, 'ca.crt'));
  const get = (path, options) => localRequest(path, { ca, ports, ...options });
  const asJSON = response => JSON.parse(response.bytes.toString());
  async function eventually(check, message) {
    let last;
    for (let attempt = 0; attempt < 40; attempt++) {
      try { await check(); return; } catch (error) { last = error; }
      await delay(500);
    }
    throw new Error(message, { cause: last });
  }
  await eventually(async () => assert.equal((await get('/api/themes')).status, 200), 'HTTPS catalog did not become ready');
  // A test with the wrong CA must fail: no insecure transport escape hatch.
  await assert.rejects(localRequest('/api/themes', { ca: [], ports }), error => /certificate|issuer|self.signed/i.test(error.message));
  for (const path of ['/', '/api/themes?limit=1', '/themes/9007199254740993']) {
    const redirect = await get(path, { secure: false });
    assert.equal(redirect.status, 301);
    assert.equal(redirect.headers.location, `https://moodle-shop.test:${ports.https}${path}`);
    assert.equal((await get(path)).status, 200, 'redirect target terminates without another redirect');
  }
  assert.deepEqual(asJSON(await get('/api/themes')), { items: [], nextCursor: null });
  const fixture = JSON.parse(readFileSync(resolve(root, 'contracts/theme/fixtures/valid/editor-export.json'), 'utf8'));
  const id = '9007199254740993';
  const quote = value => `'${value.replaceAll("'", "''")}'`;
  const values = [fixture.name, fixture.site, fixture.author, fixture.description, fixture.version, JSON.stringify(fixture.rules)].map(quote);
  const seed = `INSERT INTO themes (id, name, site, author, description, version, rules) VALUES (${id}, ${values.join(', ')}) ON CONFLICT (id) DO NOTHING;`;
  sql(seed); sql(seed);
  let downloadBytes;
  async function retained() {
    const catalog = await get('/api/themes?limit=1');
    assert.equal(catalog.status, 200);
    const items = asJSON(catalog).items;
    assert.equal(items.length, 1);
    assert.equal(items[0].id, id);
    assert.equal(asJSON(await get(`/api/themes/${id}`)).id, id);
    const download = await get(`/api/themes/${id}/download`);
    assert.equal(download.status, 200);
    assert.match(download.headers['content-type'], /application\/json/);
    assert.match(download.headers['content-disposition'], /theme-9007199254740993\.json/);
    assert.deepEqual(asJSON(download), fixture);
    if (downloadBytes) assert.deepEqual(download.bytes, downloadBytes);
    downloadBytes = download.bytes;
  }
  await retained();
  // Compare actual Go response bytes through a separate internal reference path.
  const direct = await fetch(`${directOrigin}/api/themes/${id}/download`, { signal: AbortSignal.timeout(5000) });
  assert.equal(direct.status, 200);
  assert.deepEqual(downloadBytes, Buffer.from(await direct.arrayBuffer()), 'gateway preserves Go attachment bytes');
  const index = await get('/');
  assert.equal(index.status, 200);
  assert.match(index.headers['content-type'], /text\/html/);
  for (let refresh = 0; refresh < 2; refresh++) {
    const deep = await get(`/themes/${id}`);
    assert.equal(deep.status, 200);
    assert.deepEqual(deep.bytes, index.bytes);
  }
  const asset = index.bytes.toString().match(/src="(\/assets\/[^" ]+\.js)"/);
  assert.ok(asset, 'built index references a JS asset');
  assert.equal((await get(asset[1])).status, 200);
  // The current Go catch-all returns its JSON API banner for unknown paths.
  // Preserve that behavior; exact /api must still reach Go rather than Nginx.
  for (const [path, status] of [['/api', 200], ['/api/', 200], ['/api/missing', 200], ['/api/themes?limit=0', 400], ['/api/themes/0', 404], ['/api/themes/0/download', 404]]) {
    const response = await get(path);
    assert.equal(response.status, status, path);
    assert.doesNotMatch(response.headers['content-type'] || '', /text\/html/, path);
    if (path.startsWith('/api/themes')) { assert.match(response.headers['content-type'], /application\/json/); assert.ok(asJSON(response).error); }
  }
  for (const path of ['/apix', '/apiary', '/api.json']) {
    const response = await get(path);
    assert.equal(response.status, path.includes('.') ? 404 : 200, path);
    assert.match(response.headers['content-type'], /text\/html/);
  }
  for (const path of ['/assets/missing.js', '/assets/missing', '/design/missing', '/missing.css', '/themes/missing.js']) {
    assert.equal((await get(path)).status, 404, path);
  }
  assert.equal((await get(`/themes/${id}`, { headers: { Accept: 'application/json' } })).status, 404);
  assert.equal((await get(`/themes/${id}`, { method: 'POST' })).status, 404);
  for (const path of ['/metrics', '/debug/vars', '/_status', '/ready']) {
    assert.equal((await get(path, { headers: { Accept: 'application/json' } })).status, 404, 'operational endpoints are not routed publicly');
  }
  // Verify listener attachment and reference resolution as well as live traffic.
  for (const route of json(['get', 'httproutes']).items) {
    const parents = route.status?.parents || [];
    assert.equal(parents.length, 1);
    for (const type of ['Accepted', 'ResolvedRefs']) assert.ok(parents[0].conditions.some(c => c.type === type && c.status === 'True'), `${route.metadata.name}: ${type}`);
  }
  const webUID = json(['get', 'pods', '-l', 'app=web']).items[0].metadata.uid;
  try {
    k(['scale', 'deployment/backend', '--replicas=0']);
    await eventually(async () => {
      const response = await get('/api/themes');
      assert.equal(response.status, 503);
      assert.doesNotMatch(response.headers['content-type'] || '', /text\/html/);
      assert.ok(!response.bytes.equals(index.bytes));
    }, 'API outage did not become a gateway 503');
    assert.equal((await get('/')).status, 200);
    assert.equal((await get(asset[1])).status, 200);
    assert.equal((await get('/assets/missing.js')).status, 404);
  } finally {
    k(['scale', 'deployment/backend', '--replicas=1']);
    rollout('deployment/backend');
  }
  await eventually(retained, 'API did not recover');
  assert.equal(json(['get', 'pods', '-l', 'app=web']).items[0].metadata.uid, webUID);
  k(['delete', 'pod', 'db-0', '--wait=true', '--timeout=90s'], { timeout: 100_000 });
  rollout('statefulset/db');
  await eventually(retained, 'Database replacement lost fixture or API did not recover');
  console.log(`HTTPS smoke passed (Envoy Gateway ${gatewayVersion}): CA verification, redirects, prefix boundaries, string IDs, download bytes, deep-link refresh, assets, API outage/recovery, retained database fixture.`);
}
