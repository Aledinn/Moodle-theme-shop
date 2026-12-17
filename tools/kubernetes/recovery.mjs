import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { performance } from 'node:perf_hooks';

export async function verifyRecovery({ root, state, run, k, sql, rollout, portForward, manifests, namespace }) {
  const fixture = JSON.parse(readFileSync(resolve(root, 'contracts/theme/fixtures/valid/editor-export.json'), 'utf8'));
  const dataset = [
    { id: '9007199254740993', ...fixture },
    { id: '9007199254740995', ...fixture, name: "L'élève — dark", version: '2.0',
      description: 'A "high contrast" variant.', rules: [{ selector: 'h2', properties: { color: '#ffffff' } }] },
  ];
  async function get(origin, path) {
    const response = await fetch(`${origin}${path}`, { signal: AbortSignal.timeout(10_000) });
    assert.equal(response.status, 200, path);
    return response;
  }
  async function verifyDownloads(origin) {
    for (const { id, ...portable } of dataset) {
      const response = await get(origin, `/api/themes/${id}/download`);
      assert.match(response.headers.get('content-type'), /^application\/json\b/);
      assert.match(response.headers.get('content-disposition'), new RegExp(`theme-${id}\\.json`));
      assert.deepEqual(await response.json(), portable, 'Go validates and exports the portable document');
    }
  }
  const quote = value => `'${value.replaceAll("'", "''")}'`;
  for (const row of dataset) {
    const values = [row.name, row.site, row.author, row.description, row.version, JSON.stringify(row.rules)].map(quote);
    sql(`INSERT INTO themes (id, name, site, author, description, version, rules) VALUES (${row.id}, ${values.join(', ')});`);
  }
  await verifyDownloads(await portForward('backend'));
  sql(`INSERT INTO shop_accounts (id, nickname, recovery_email)
    VALUES ('synthetic-recovery-account', 'RecoveryFixture', 'fixture@example.test');`);

  const executable = resolve(state, process.platform === 'win32' ? 'catalog-recovery.exe' : 'catalog-recovery');
  run('go', ['-C', 'apps/backend', 'build', '-o', executable, './cmd/catalog-recovery'], { timeout: 180_000 });
  const target = 'moodle-shop-recovery';
  const sqlDSN = origin => `postgresql://root@${new URL(origin).host}/mydb?sslmode=disable&connect_timeout=5`;
  const sourceDSN = sqlDSN(await portForward('db', 26257));
  const artifact = resolve(state, 'catalog-backup.json');
  const backup = (dsn, file) => run(executable, ['backup', '--file', file], {
    env: { ...process.env, SHOP_BACKUP_SOURCE_DSN: dsn }, timeout: 130_000,
  });
  const saved = file => JSON.parse(readFileSync(file, 'utf8')).catalog;
  backup(sourceDSN, artifact);
  const snapshot = saved(artifact);
  assert.deepEqual(snapshot.themes, dataset, 'backup matches the complete deterministic dataset');

  const sourcePVC = k(['get', 'pvc/data-db-0', '-o', 'jsonpath={.metadata.uid}'], { capture: true });
  const recoveryStarted = performance.now();
  // This namespace is created only inside the freshly owned smoke cluster.
  // Never reuse a namespace or a claim from another invocation.
  k(['create', 'namespace', target]);
  const targetResources = manifests
    .split(/^---\s*$/m)
    .filter(document => !/^kind: Namespace$/m.test(document))
    .join('---\n')
    .replaceAll(`namespace: ${namespace}`, `namespace: ${target}`);
  k(['create', '-f', '-'], { input: targetResources }, target);
  rollout('statefulset/db', target);
  k(['wait', '--for=condition=complete', 'job/bootstrap', '--timeout=240s'], { timeout: 250_000 }, target);
  const targetPVC = k(['get', 'pvc/data-db-0', '-o', 'jsonpath={.metadata.uid}'], { capture: true }, target);
  assert.ok(sourcePVC && targetPVC && sourcePVC !== targetPVC, 'restore uses a distinct fresh PVC');

  const idResult = k(['exec', 'db-0', '--', '/cockroach/cockroach', 'sql', '--insecure', '--format=csv',
    '-e', 'SELECT crdb_internal.cluster_id() AS id'], { capture: true }, target);
  const targetID = idResult.trim().split(/\r?\n/).at(-1);
  assert.match(targetID, /^[0-9a-f-]{36}$/);
  assert.notEqual(targetID, snapshot.clusterId);
  const targetDSN = sqlDSN(await portForward('db', 26257, target));
  const restore = (file, dsn = targetDSN, id = targetID) => run(executable,
    ['restore', '--file', file, '--target-cluster-id', id],
    { env: { ...process.env, SHOP_BACKUP_TARGET_DSN: dsn }, timeout: 130_000, capture: true, captureErrors: true });
  function rejected(file, pattern, dsn, id) {
    assert.throws(() => restore(file, dsn, id), pattern);
  }

  const corrupt = resolve(state, 'corrupt-backup.json');
  const original = readFileSync(artifact, 'utf8');
  assert.doesNotMatch(original, /synthetic-recovery-account|RecoveryFixture|fixture@example\.test/);
  const damaged = original.replace('"name":"Active Editing Theme"', '"name":"Active Editing Theme damaged"');
  assert.notEqual(damaged, original, 'fixture corruption changes bytes while retaining the checksum');
  writeFileSync(corrupt, damaged, { mode: 0o600 });
  rejected(resolve(state, 'missing-backup.json'), /open backup/);
  rejected(corrupt, /SHA-256 mismatch/);
  rejected(artifact, /backup source cluster/, sourceDSN, snapshot.clusterId);
  rejected(artifact, /does not match/, sourceDSN, targetID);
  console.log('Recovery refused a missing artifact, corrupt artifact, source cluster, and mismatched target ID.');

  rollout('deployment/backend', target);
  const api = await portForward('backend', 8080, target);
  assert.deepEqual(await (await get(api, '/api/themes')).json(), { items: [], nextCursor: null });
  console.log(restore(artifact).trim());
  const restoredAccounts = k(['exec', 'db-0', '--', '/cockroach/cockroach', 'sql', '--insecure',
    '--database=mydb', '--format=tsv', '-e', 'SELECT count(*) FROM shop_accounts'], { capture: true }, target);
  assert.equal(restoredAccounts.trim().split(/\r?\n/).at(-1), '0', 'catalog restore leaves the account store empty');

  const summaries = dataset.map(({ rules, ...metadata }) => metadata);
  const list = await (await get(api, '/api/themes')).json();
  assert.deepEqual(list, { items: summaries, nextCursor: null });
  await verifyDownloads(api);
  const elapsed = ((performance.now() - recoveryStarted) / 1000).toFixed(2);
  rejected(artifact, /already contains themes/);
  console.log('Recovery refused a second restore into the populated target.');
  const checkSource = resolve(state, 'source-after-recovery.json');
  backup(sourceDSN, checkSource);
  assert.deepEqual(saved(checkSource).themes, dataset, 'source retained the original dataset');
  console.log(`Recovery smoke passed: 2 themes and both contract downloads; snapshot=${snapshot.timestamp}; fresh target to verified downloads=${elapsed}s (includes refusal checks).`);
}
