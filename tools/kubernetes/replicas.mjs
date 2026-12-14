import assert from 'node:assert/strict';
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { generateLoad, seedSQL } from './replica-load.mjs';

export async function verifyReplicas({ k, json, sql, rollout, portForward, gateway, command, fixture, output, full }) {
  const options = { rate: full ? 40 : 10, seconds: full ? 30 : 8, timeoutMs: 2000, maxInFlight: 64 };
  const warmupSeconds = full ? 10 : 2;
  const origin = await portForward(`pod/${gateway}`);
  const pods = () => json(['get', 'pods', '-l', 'app=backend']).items.filter(pod =>
    !pod.metadata.deletionTimestamp && pod.status.conditions?.some(condition =>
      condition.type === 'Ready' && condition.status === 'True'));
  const nodes = json(['get', 'nodes']).items.map(node => ({
    name: node.metadata.name, capacity: node.status.capacity, allocatable: node.status.allocatable,
    kubeletVersion: node.status.nodeInfo.kubeletVersion,
  }));
  const gatewayImages = json(['get', 'pod', gateway]).status.containerStatuses
    .map(({ image, imageID }) => ({ image, imageID }));
  const evidence = { options, warmupSeconds, keepAlive: { clientToGateway: true, gatewayToBackend: false },
    cache: 'Retained dataset with repeated warmup; no cache flush.', nodes, gatewayImages, runs: {} };
  const save = (file, value) => writeFileSync(resolve(output, file), JSON.stringify(value, null, 2));
  mkdirSync(output, { recursive: true });
  sql(seedSQL(fixture));

  async function snapshot(pod) {
    const metrics = await portForward(`pod/${pod.metadata.name}`, 9090);
    return async () => {
      const response = await fetch(`${metrics}/metrics`, { signal: AbortSignal.timeout(3000) });
      assert.equal(response.status, 200);
      const body = await response.text();
      const scalar = metric => Number(body.match(new RegExp(`^${metric} (\\S+)$`, 'm'))?.[1]);
      return {
        requests: [...body.matchAll(/^shop_http_requests_total\{[^\n]*route="\/api\/[^"]*"[^\n]*status="200"[^\n]*\} (\S+)$/gm)]
          .reduce((sum, match) => sum + Number(match[1]), 0),
        cpuSeconds: scalar('process_cpu_seconds_total'), rssBytes: scalar('process_resident_memory_bytes'),
      };
    };
  }

  async function run(name, action, settings = options, verifyMeasurement) {
    const warmup = await generateLoad(origin, { ...options, seconds: warmupSeconds });
    save(`${name}-warmup.json`, warmup);
    const ready = pods();
    const probes = action ? [] : await Promise.all(ready.map(snapshot));
    const before = await Promise.all(probes.map(read => read()));
    const measured = await generateLoad(origin, settings, action);
    save(`${name}.json`, measured.samples);
    const after = await Promise.all(probes.map(read => read()));
    const replicas = ready.map((pod, index) => {
      const { image, imageID } = pod.status.containerStatuses[0];
      return {
        name: pod.metadata.name, uid: pod.metadata.uid, image, imageID,
        resources: pod.spec.containers[0].resources,
        successfulRequestDelta: action ? null : after[index].requests - before[index].requests,
        cpuSecondsDelta: action ? null : after[index].cpuSeconds - before[index].cpuSeconds,
        rssBytesBefore: before[index]?.rssBytes, rssBytesAfter: after[index]?.rssBytes,
      };
    });
    const firstError = measured.samples.find(sample => sample.error || sample.status !== 200);
    const lastError = measured.samples.findLast(sample => sample.error || sample.status !== 200);
    const sustainedRecovery = lastError && measured.samples.find(sample => sample.dueMs > lastError.dueMs && !sample.error && sample.status === 200);
    const result = { ...measured.summary, settings, replicas, firstErrorMs: firstError?.launchedMs ?? null,
      lastErrorMs: lastError?.launchedMs ?? null, sustainedRecoveryMs: sustainedRecovery?.launchedMs ?? null,
      actionStartedMs: measured.actionStartedMs, actionFinishedMs: measured.actionFinishedMs,
      actionResult: measured.actionResult,
      actionError: measured.actionError?.message ?? null };
    evidence.runs[name] = result;
    save('summary.json', evidence);
    if (measured.actionError) throw measured.actionError;
    assert.equal(measured.summary.generator.missedSlots, 0, `${name}: load generator missed slots`);
    verifyMeasurement?.(measured);
    if (!action) {
      assert.equal(measured.summary.successful, measured.summary.offered, `${name}: steady-state requests failed`);
      assert.ok(replicas.length && replicas.every(pod => pod.successfulRequestDelta > 0), `${name}: expected traffic on each ready replica`);
      assert.ok(replicas.every(pod => Number.isFinite(pod.cpuSecondsDelta) && Number.isFinite(pod.rssBytesAfter)),
        `${name}: missing process resource metrics`);
    }
    return result;
  }

  async function waitForEndpoints(service, count, timeoutMs = 45_000) {
    const until = performance.now() + timeoutMs;
    do {
      const { items } = JSON.parse(await command(['get', 'endpointslices', '-l',
        `kubernetes.io/service-name=${service}`, '-o', 'json']));
      if (items.flatMap(slice => slice.endpoints).filter(endpoint => endpoint.conditions.ready).length === count) return;
      await delay(500);
    } while (performance.now() < until);
    throw new Error(`${service} did not converge to ${count} ready endpoints`);
  }

  // Fixed per-pod budgets isolate the effect of adding capacity. Total budgets double.
  await run('one-replica');
  k(['scale', 'deployment/backend', '--replicas=2']);
  rollout('deployment/backend');
  await waitForEndpoints('backend', 2);
  assert.equal(pods().length, 2);
  await run('two-replicas');
  if (full) {
    const victim = pods()[0].metadata.name;
    await run('delete-pod', () => command(['delete', 'pod', victim, '--wait=false']));
    rollout('deployment/backend');
    await run('rollout', () => command(['rollout', 'restart', 'deployment/backend']));
    rollout('deployment/backend');
    await run('rollback', () => command(['rollout', 'undo', 'deployment/backend']));
    rollout('deployment/backend');
    await run('database-unavailable', async elapsedMs => {
      let unavailableMs;
      let restoreRequestedMs;
      await command(['scale', 'statefulset/db', '--replicas=0']);
      try {
        await waitForEndpoints('db', 0);
        // CockroachDB may serve existing connections throughout its 60s pod
        // termination grace period, before API readiness starts failing.
        await waitForEndpoints('backend', 0, 80_000);
        unavailableMs = elapsedMs();
        await delay(3000);
      } finally {
        restoreRequestedMs = elapsedMs();
        await command(['scale', 'statefulset/db', '--replicas=1']);
      }
      await waitForEndpoints('backend', 2);
      return { unavailableMs, restoreRequestedMs, endpointsRecoveredMs: elapsedMs() };
    }, { ...options, seconds: 150, actionAtSeconds: 5, maxInFlight: 128 }, ({ samples, actionResult }) => {
      const { unavailableMs, restoreRequestedMs, endpointsRecoveredMs } = actionResult;
      assert.ok(samples.some(sample => sample.launchedMs >= unavailableMs && sample.launchedMs < restoreRequestedMs &&
        sample.status >= 500 && sample.status < 600), 'expected HTTP 5xx while both Services had zero ready endpoints');
      const afterRecovery = samples.filter(sample => sample.launchedMs >= endpointsRecoveredMs);
      assert.ok(afterRecovery.length && afterRecovery.at(-1).status === 200 && !afterRecovery.at(-1).error,
        'expected successful traffic after the API Service regained two ready endpoints');
    });
    rollout('statefulset/db');
    k(['wait', '--for=condition=ready', 'pod', '-l', 'app=backend', '--timeout=120s'], { timeout: 130_000 });
    await run('recovered');
  }
  console.log(`Replica experiment evidence: ${output}`);
}
