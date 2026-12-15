import assert from 'node:assert/strict';
import { execFile, spawn, spawnSync } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { closeSync, existsSync, mkdirSync, openSync, readFileSync, rmSync, statfsSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';
import { prepareTLS, verifyTLS, freeLoopbackPort } from './tls.mjs';
import { verifyMonitoring, testAlertRules } from './monitoring.mjs';
import { verifyReplicas } from './replicas.mjs';
import { verifyRecovery } from './recovery.mjs';

const root = fileURLToPath(new URL('../../', import.meta.url));
const replicaMode = process.argv[2];
const replicaOnly = ['replica-smoke', 'replica-full', 'replica-multi-worker'].includes(replicaMode);
const multiWorker = replicaMode === 'replica-multi-worker';
const recoveryOnly = replicaMode === 'recovery-smoke';
const action = replicaOnly || recoveryOnly ? 'smoke' : replicaMode;
assert.match(action || '', /^(tls-|monitor-|tls-monitor-)?(render|up|smoke|down)$/, 'Usage: node tools/kubernetes/local.mjs [tls-|monitor-|tls-monitor-]render|up|smoke|down or recovery-smoke');
const tls = action.startsWith('tls-');
const monitoring = action.includes('monitor-');
const operation = action.replace(/^(tls-monitor-|tls-|monitor-)/, '');
const smoke = operation === 'smoke';
const replicaExperiment = smoke && !tls && !monitoring && !recoveryOnly && (replicaOnly || process.env.KUBE_REPLICA_SMOKE === '1');
const cluster = recoveryOnly ? `moodle-shop-test-${randomUUID().replaceAll('-', '')}`
  : smoke ? (process.env.KUBE_TEST_CLUSTER || `moodle-shop-test-${randomUUID().slice(0, 8)}`)
    : tls && monitoring ? 'moodle-shop-tls-monitor' : tls ? 'moodle-shop-tls' : monitoring ? 'moodle-shop-monitor' : 'moodle-shop-local';
assert.ok(!smoke || /^moodle-shop-test-[a-z0-9-]{1,35}$/.test(cluster), 'Test cluster must have a scoped moodle-shop-test-* name');
const namespace = 'moodle-shop-local';
const cache = resolve(root, process.env.KUBE_CACHE_DIR || '.cache');
const state = resolve(cache, 'kubernetes', cluster);
const kubeconfig = resolve(state, 'kubeconfig');
const marker = resolve(state, 'owned');
const kind = process.env.KIND_BIN || 'kind';
const kubectl = process.env.KUBECTL_BIN || 'kubectl';
const deadline = Date.now() + 30 * 60_000;
let owned = false;
const forwards = [];
let browser;
let cleaning = false;
const ports = { http: 8080, https: 8443 };

function run(bin, args, { input, timeout = 60_000, capture = false, captureErrors = false, env = process.env } = {}) {
  const remaining = cleaning ? timeout : Math.min(timeout, deadline - Date.now());
  assert.ok(remaining > 0, '30-minute execution deadline exceeded');
  const result = spawnSync(bin, args, {
    cwd: root, env, encoding: 'utf8', input, timeout: remaining,
    maxBuffer: 16 * 1024 * 1024,
    stdio: ['pipe', capture ? 'pipe' : 'inherit', captureErrors ? 'pipe' : 'inherit'],
  });
  if (result.error) throw result.error;
  if (captureErrors && result.status !== 0) throw new Error(result.stderr.trim() || `Process failed (${result.signal || result.status})`);
  assert.equal(result.status, 0, `${bin} ${args.join(' ')} failed (${result.signal || result.status})`);
  return result.stdout || '';
}
const k = (args, options, ns = namespace) => run(kubectl, ['--kubeconfig', kubeconfig, '--context', `kind-${cluster}`, '--request-timeout=15s', '-n', ns, ...args], options);
const command = args => new Promise((done, reject) => {
  execFile(kubectl, ['--kubeconfig', kubeconfig, '--context', `kind-${cluster}`,
    '--request-timeout=15s', '-n', namespace, ...args], { cwd: root, timeout: 20_000 },
  (error, stdout) => error ? reject(error) : done(stdout));
});
async function patch(resource, name, body, status = false) {
  const file = resolve(state, `patch-${randomUUID()}.json`);
  writeFileSync(file, JSON.stringify(body));
  try {
    return await command(['patch', resource, name, '--type=strategic', '--patch-file', file,
      ...(status ? ['--subresource=status'] : [])]);
  } finally { rmSync(file, { force: true }); }
}
const json = args => JSON.parse(k([...args, '-o', 'json'], { capture: true }));
const rollout = (resource, ns) => k(['rollout', 'status', resource, '--timeout=240s'], { timeout: 250_000 }, ns);
const sql = input => k(['exec', '-i', 'db-0', '--', '/cockroach/cockroach', 'sql', '--insecure', '--database=mydb'], { input, timeout: 30_000 });

async function runBrowserScript(script, env, timeout) {
  const remaining = Math.min(timeout, deadline - Date.now());
  assert.ok(remaining > 0, '30-minute execution deadline exceeded');
  // Keep this event loop responsive to the open browser and forwarding process.
  const child = spawn(process.execPath, [script], { cwd: root, env, stdio: 'inherit', timeout: remaining });
  await new Promise((done, reject) => {
    child.once('error', reject);
    child.once('exit', (code, signal) => code === 0 ? done() : reject(new Error(`${script} failed (${signal || code})`)));
  });
}

function render(tag = '0.1.0-local') {
  let manifests = run(kubectl, ['kustomize', `deploy/kubernetes/overlays/${tls && monitoring ? 'tls-monitoring' : tls ? 'tls' : monitoring ? 'monitoring' : 'local'}`], { capture: true })
    .replaceAll('moodle-shop-api:0.1.0-local', `moodle-shop-api:${tag}`)
    .replaceAll('moodle-shop-web:0.1.0-local', `moodle-shop-web:${tag}`)
    .replace('port: 8443', `port: ${ports.https}`);
  if (monitoring && smoke) manifests = testAlertRules(manifests);
  return manifests;
}

function configureReplicaGateway() {
  const web = json(['get', 'deployment', 'web']);
  const configName = web.spec.template.spec.volumes.find(volume => volume.name === 'nginx').configMap.name;
  const config = json(['get', 'configmap', configName]);
  // Kubernetes selects an endpoint per upstream TCP connection. Open a new
  // connection per request so a serial workload can sample the Service.
  const upstream = 'server backend:8080;';
  const original = config.data['default.conf'];
  assert.ok(original.includes(upstream), 'Expected Nginx backend upstream in the replica experiment');
  const patch = { data: { 'default.conf': original.replace(upstream, `keepalive 0; ${upstream}`) } };
  const patchFile = resolve(state, 'replica-gateway-patch.json');
  writeFileSync(patchFile, JSON.stringify(patch));
  k(['patch', 'configmap', configName, '--type=merge', '--patch-file', patchFile]);
  k(['rollout', 'restart', 'deployment/web']);
  rollout('deployment/web');
  const active = json(['get', 'pods', '-l', 'app=web']).items.filter(pod =>
    !pod.metadata.deletionTimestamp && pod.status.conditions?.some(condition =>
      condition.type === 'Ready' && condition.status === 'True'));
  assert.equal(active.length, 1, 'Expected one ready gateway pod for the replica experiment');
  return active[0].metadata.name;
}

function removeCluster() {
  // Never use the current kubectl context or delete arbitrary clusters/namespaces.
  if (!owned) return;
  cleaning = true;
  run(kind, ['delete', 'cluster', '--name', cluster, '--kubeconfig', kubeconfig], { timeout: 120_000 });
  rmSync(state, { recursive: true, force: true });
  owned = false;
}

async function portForward(service = 'web', port = 8080, ns = namespace) {
  // Write directly to disk: synchronous kubectl waits must never fill a pipe
  // and block forwarding while browsers are making requests.
  const log = resolve(state, `port-forward-${forwards.length}-${service.replace('/', '-')}.log`);
  const fd = openSync(log, 'w');
  const forward = spawn(kubectl, ['--kubeconfig', kubeconfig, '--context', `kind-${cluster}`, '-n', ns,
    'port-forward', '--address=127.0.0.1', service.includes('/') ? service : `service/${service}`, `:${port}`], { cwd: root, stdio: ['ignore', fd, fd] });
  forwards.push(forward);
  closeSync(fd);
  let error;
  forward.on('error', value => { error = value; });
  let output;
  for (let attempt = 0; attempt < 60; attempt++) {
    output = readFileSync(log, 'utf8').slice(-4000);
    if (error) throw error;
    assert.equal(forward.exitCode, null, `port-forward exited: ${output}`);
    const match = output.match(/Forwarding from 127\.0\.0\.1:(\d+)/);
    if (match) return `http://127.0.0.1:${match[1]}`;
    await delay(500);
  }
  throw new Error(`port-forward did not start within 30s: ${output}`);
}

async function verify(manifests) {
  const origin = await portForward();
  const get = async path => {
    const response = await fetch(`${origin}${path}`, { signal: AbortSignal.timeout(15_000) });
    assert.equal(response.status, 200, path);
    return response;
  };
  const list = async () => (await get('/api/themes?limit=12')).json();
  async function waitForRouting() {
    // Pod Ready and Service endpoint propagation are asynchronous. Also allow
    // the HTTP client to discard sockets closed during synchronous kubectl waits.
    for (let attempt = 0; attempt < 30; attempt++) {
      try {
        const response = await fetch(`${origin}/api/themes?limit=1`, { signal: AbortSignal.timeout(2000) });
        await response.arrayBuffer();
        if (response.status === 200) return;
      } catch { /* Retry transport/gateway failures only during convergence. */ }
      await delay(500);
    }
    throw new Error('Catalog routing did not recover within 30 bounded attempts');
  }
  await waitForRouting();
  assert.deepEqual(await list(), { items: [], nextCursor: null }, 'new PVC initializes empty');
  const require = createRequire(resolve(root, 'apps/web/package.json'));
  const { chromium } = require('playwright');
  browser = await chromium.launch();
  const page = await browser.newPage();
  page.setDefaultTimeout(15_000);
  await page.goto(origin);
  await page.getByText('Loading themes...', { exact: true }).waitFor({ state: 'detached' });
  assert.equal(await page.getByRole('article').count(), 0);
  assert.equal(await page.getByRole('alert').count(), 0);

  const fixture = JSON.parse(readFileSync(resolve(root, 'contracts/theme/fixtures/valid/editor-export.json'), 'utf8'));
  const id = '9007199254740993';
  const quote = value => `'${value.replaceAll("'", "''")}'`;
  const values = [fixture.name, fixture.site, fixture.author, fixture.description, fixture.version, JSON.stringify(fixture.rules)].map(quote);
  const seed = `INSERT INTO themes (id, name, site, author, description, version, rules) VALUES (${id}, ${values.join(', ')}) ON CONFLICT (id) DO NOTHING;`;
  sql(seed);
  sql(seed);

  // Rerun the actual Job against retained data; IF NOT EXISTS must be harmless.
  k(['delete', 'job', 'bootstrap', '--wait=true', '--timeout=30s']);
  k(['apply', '-f', '-'], { input: manifests });
  k(['wait', '--for=condition=complete', 'job/bootstrap', '--timeout=240s'], { timeout: 250_000 });

  async function openCatalogAfterRecovery() {
    // Node's successful probe can precede recovery on Chromium's connection.
    // Retry an actual catalog navigation only when its API request failed in transit.
    for (let attempt = 1; attempt <= 3; attempt++) {
      const [request] = await Promise.all([
        page.waitForRequest(request => request.method() === 'GET' &&
          new URL(request.url()).pathname === '/api/themes'),
        page.goto(origin),
      ]);
      const response = await request.response();
      const status = response?.status();
      if (status === 200) return;
      const failure = status ?? request.failure()?.errorText ?? 'no response';
      assert.ok(attempt < 3 && (status === undefined || [502, 503, 504].includes(status)),
        `Browser catalog request failed after rollout (attempt ${attempt}): ${failure}`);
      console.warn(`Browser catalog request during recovery (attempt ${attempt}): ${failure}`);
      await delay(500);
    }
  }

  async function retained({ afterDisruption = false } = {}) {
    const catalog = await list();
    assert.equal(catalog.items.length, 1);
    assert.equal(catalog.items[0].id, id);
    assert.equal(catalog.nextCursor, null);
    const detail = await (await get(`/api/themes/${id}`)).json();
    assert.equal(detail.id, id);
    assert.equal(detail.name, fixture.name);
    const download = await get(`/api/themes/${id}/download`);
    assert.match(download.headers.get('content-type'), /application\/json/);
    assert.match(download.headers.get('content-disposition'), /theme-9007199254740993\.json/);
    assert.deepEqual(await download.json(), fixture);
    if (afterDisruption) await openCatalogAfterRecovery();
    else await page.goto(origin);
    await page.getByRole('link', { name: fixture.name, exact: true }).waitFor();
    await page.goto(`${origin}/themes/${id}`);
    await page.reload();
    await page.getByRole('heading', { name: fixture.name, exact: true }).waitFor();
    const downloading = page.waitForEvent('download');
    await page.getByRole('button', { name: 'Download theme JSON', exact: true }).click();
    const file = await downloading;
    assert.equal(file.suggestedFilename(), `theme-${id}.json`);
    assert.equal(await file.failure(), null);
    assert.deepEqual(JSON.parse(readFileSync(await file.path(), 'utf8')), fixture);
  }
  await retained();
  const before = json(['get', 'pods', '-l', 'app=backend']).items[0].metadata.uid;
  const webBefore = json(['get', 'pods', '-l', 'app=web']).items[0].metadata.uid;
  k(['rollout', 'restart', 'deployment/backend']);
  rollout('deployment/backend');
  assert.notEqual(json(['get', 'pods', '-l', 'app=backend']).items.find(p => !p.metadata.deletionTimestamp).metadata.uid, before);
  assert.equal(json(['get', 'pods', '-l', 'app=web']).items[0].metadata.uid, webBefore, 'Nginx stays running');
  await waitForRouting();
  await retained({ afterDisruption: true });
  // Also prove that the data is on the PVC, not only in a database process.
  k(['delete', 'pod', 'db-0', '--wait=true', '--timeout=90s'], { timeout: 100_000 });
  rollout('statefulset/db');
  k(['wait', '--for=condition=ready', 'pod', '-l', 'app=backend', '--timeout=120s'], { timeout: 130_000 });
  await waitForRouting();
  await retained({ afterDisruption: true });
  await runBrowserScript('apps/web/tests/browser-smoke.mjs', { ...process.env, WEB_URL: origin }, 120_000);
  // Existing complete download/import/apply check, now against the cluster API.
  await runBrowserScript('apps/web/tests/extension-shop.mjs', { ...process.env, FLOW_SHOP_URL: origin }, 180_000);
  console.log(`Kubernetes smoke passed: ${cluster}; empty initialization, idempotent bootstrap/seed, catalog/details/download, API and database replacement, extension import/apply.`);
}

try {
  if (operation === 'render') {
    process.stdout.write(render());
  } else {
    assert.match(run(kind, ['version'], { capture: true }), /kind v0\.33\.0\b/, 'Install kind v0.33.0');
    const clusters = run(kind, ['get', 'clusters'], { capture: true }).trim().split(/\s+/);
    if (operation === 'down') {
      assert.ok(existsSync(marker) && existsSync(kubeconfig), `No ownership record at ${state}; refusing deletion`);
      owned = true;
      removeCluster();
    } else {
      if (tls) assert.match(run(process.env.OPENSSL_BIN || 'openssl', ['version'], { capture: true }), /^OpenSSL 3\./, 'Install OpenSSL 3.x');
      run('docker', ['info', '--format', '{{.ServerVersion}}']);
      if (monitoring) {
        const disk = statfsSync(root);
        assert.ok(disk.bavail * disk.bsize >= 8 * 1024 ** 3,
          'Monitoring bootstrap needs at least 8 GiB free on the workspace drive for images, archives and the local cluster; free space before retrying');
      }
      if (clusters.includes(cluster)) {
        assert.ok(!smoke && existsSync(marker) && existsSync(kubeconfig), 'Refusing to modify a cluster without this command\'s ownership record');
        owned = true;
      } else {
        if (recoveryOnly) {
          // Each drill owns a new directory and ignores configured smoke names.
          mkdirSync(resolve(cache, 'kubernetes'), { recursive: true });
          mkdirSync(state);
        } else {
          mkdirSync(state, { recursive: true });
        }
        owned = true;
        // Record ownership after confirming absence, before interruptible creation.
        writeFileSync(marker, `${cluster}\n`);
        let config = 'deploy/kubernetes/kind.yaml';
        if (multiWorker) config = 'deploy/kubernetes/kind-multi-worker.yaml';
        if (tls) {
          if (smoke) {
            ports.http = await freeLoopbackPort();
            do { ports.https = await freeLoopbackPort(); } while (ports.https === ports.http);
          }
          config = resolve(state, 'kind.yaml');
          writeFileSync(config, readFileSync(resolve(root, 'deploy/kubernetes/kind.yaml'), 'utf8') +
            `    extraPortMappings:\n      - containerPort: 30080\n        hostPort: ${ports.http}\n        listenAddress: "127.0.0.1"\n      - containerPort: 30443\n        hostPort: ${ports.https}\n        listenAddress: "127.0.0.1"\n`);
        }
        run(kind, ['create', 'cluster', '--name', cluster, '--config', config, '--kubeconfig', kubeconfig, '--wait', '180s'], { timeout: 300_000 });
      }
      // Unique version per build, including dirty working trees; never :latest.
      const revision = run('git', ['rev-parse', '--short=12', 'HEAD'], { capture: true }).trim();
      const tag = `${revision}-${randomUUID().slice(0, 8)}`;
      for (const [image, dockerfile, context, buildArgs = []] of [
        ['moodle-shop-api', 'apps/backend/dockerfile', '.', replicaMode === 'replica-full' ? ['--target', 'replica-experiment'] : []],
        ['moodle-shop-web', 'apps/web/Dockerfile', 'apps/web'],
      ]) run('docker', ['build', '-t', `${image}:${tag}`, '-f', dockerfile, ...buildArgs, context], { timeout: 600_000 });
      run(kind, ['load', 'docker-image', '--name', cluster, `moodle-shop-api:${tag}`, `moodle-shop-web:${tag}`], { timeout: 180_000 });
      const manifests = render(tag);
      if (monitoring) {
        // Pull before starting rollout deadlines, then load into kind. This also
        // works where Docker can reach registries but nested nodes cannot.
        const runtimeImages = [...new Set([...manifests.matchAll(/^\s+image: (\S+)$/gm)].map(match => match[1]))]
          .filter(image => !image.startsWith('moodle-shop-'));
        for (const image of runtimeImages) run('docker', ['pull', image], { timeout: 300_000 });
        // Docker's containerd image store can retain a multi-platform index with
        // only the host's blobs. Export just that platform for kind's importer.
        const platform = run('docker', ['image', 'inspect', '--format', '{{.Os}}/{{.Architecture}}', runtimeImages[0]], { capture: true }).trim();
        const archive = resolve(state, 'runtime-images.tar');
        try {
          run('docker', ['image', 'save', '--platform', platform, '-o', archive, ...runtimeImages], { timeout: 180_000 });
          run(kind, ['load', 'image-archive', '--name', cluster, archive], { timeout: 240_000 });
        } finally { rmSync(archive, { force: true }); }
      }
      writeFileSync(resolve(state, 'resources.yaml'), manifests);
      // Existing Job templates are immutable; recreate just this namespace's Job.
      k(['delete', 'job', 'bootstrap', '--ignore-not-found', '--wait=true', '--timeout=30s']);
      // Create the namespace before server-side schema/admission validation.
      k(['apply', '-f', 'deploy/kubernetes/overlays/local/namespace.yaml']);
      if (multiWorker) {
        const control = json(['get', 'node', `${cluster}-control-plane`]);
        if (control.spec.taints?.some(taint => taint.key === 'node-role.kubernetes.io/control-plane')) {
          k(['taint', 'node', control.metadata.name, 'node-role.kubernetes.io/control-plane-']);
        }
        for (const node of [`${cluster}-worker`, `${cluster}-worker2`]) {
          k(['label', 'node', node, 'shop-replica-worker=true']);
          k(['taint', 'node', node, 'shop-replica-worker=true:NoSchedule']);
        }
      }
      if (tls) prepareTLS({ run, k, state });
      k(['apply', '--dry-run=server', '-f', '-'], { input: manifests });
      k(['apply', '-f', '-'], { input: manifests });
      rollout('statefulset/db');
      k(['wait', '--for=condition=complete', 'job/bootstrap', '--timeout=240s'], { timeout: 250_000 });
      rollout('deployment/backend');
      rollout('deployment/web');
      if (monitoring) {
        if (tls) k(['wait', '--for=condition=Programmed', 'gateway/shop', '--timeout=240s'], { timeout: 250_000 });
        for (const app of ['kube-state-metrics', 'prometheus', 'grafana']) rollout(`deployment/${app}`);
        if (smoke) await verifyMonitoring({ k, json, sql, rollout, portForward, state, root, tls, ports });
        else console.log(`Monitoring ready in ${cluster}. See docs/observability.md for loopback port-forwards, retention, alerts and validation.`);
      } else if (tls) {
        k(['wait', '--for=condition=Programmed', 'gateway/shop', '--timeout=240s'], { timeout: 250_000 });
        if (smoke) await verifyTLS({ k, json, sql, rollout, state, root, ports, directOrigin: await portForward('backend') });
        else console.log(`HTTPS ready: https://moodle-shop.test:8443 (HTTP redirect: port 8080).\nMap moodle-shop.test to 127.0.0.1 and trust ${resolve(state, 'ca.crt')} in your browser.\nSee docs/local-https.md. Images: ${tag}`);
      } else if (recoveryOnly) {
        await verifyRecovery({ root, state, run, k, sql, rollout, portForward, manifests, namespace });
      } else if (smoke) {
        if (!replicaOnly) await verify(manifests);
        if (replicaExperiment) {
          const gateway = configureReplicaGateway();
          const fixture = JSON.parse(readFileSync(resolve(root, 'contracts/theme/fixtures/valid/editor-export.json'), 'utf8'));
          const workerPower = (action, node) => new Promise((done, reject) => {
            assert.ok(multiWorker && owned && [`${cluster}-worker`, `${cluster}-worker2`].includes(node));
            execFile('docker', [action, ...(action === 'stop' ? ['--time', '0'] : []), node],
              { cwd: root, timeout: 30_000 }, (error, stdout) => error ? reject(error) : done(stdout));
          });
          await verifyReplicas({ k, json, sql, rollout, portForward, gateway, command, patch, fixture,
            output: resolve(cache, 'kubernetes-replica-evidence', cluster),
            full: replicaMode === 'replica-full', workerPower: multiWorker ? workerPower : null });
        }
      } else console.log(`Ready. Temporary local access:\nkubectl --kubeconfig "${kubeconfig}" --context kind-${cluster} -n ${namespace} port-forward --address=127.0.0.1 service/web 8090:8080\nOpen http://127.0.0.1:8090 (API: /api/themes). Stop port-forward with Ctrl+C.\nImages: ${tag}`);
    }
  }
} catch (error) {
  console.error(error);
  if (owned && existsSync(kubeconfig)) {
    const diagnostics = [['get', 'pods,pvc,jobs'], ['get', 'events', '--sort-by=.lastTimestamp'], ['logs', 'job/bootstrap', '--tail=50'], ['logs', 'deployment/backend', '--tail=50']];
    if (tls) diagnostics.push(['describe', 'gateway/shop'], ['describe', 'httproutes'], ['-n', 'envoy-gateway-system', 'logs', 'deployment/envoy-gateway', '--tail=50']);
    for (const args of diagnostics) {
      try { k(args); } catch { /* Diagnostics cannot hide the original failure. */ }
    }
  }
  process.exitCode = 1;
} finally {
  try { await browser?.close(); } catch (error) { console.error('Browser cleanup failed:', error); process.exitCode = 1; }
  for (const forward of forwards) {
    if (forward.exitCode !== null || forward.signalCode !== null) continue;
    forward.kill();
    await Promise.race([new Promise(done => forward.once('exit', done)), delay(5000)]);
  }
  if (smoke) {
    try { removeCluster(); } catch (error) { console.error('Scoped cleanup failed:', error); process.exitCode = 1; }
  }
}
