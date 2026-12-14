import assert from 'node:assert/strict';
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { generateLoad, seedSQL } from './replica-load.mjs';
import { checkDrain, checkReadiness, checkWorker, placeWorkers, waitFor } from './replica-faults.mjs';

// Fixed before validation using the measured local calibration runs.
const budgets = {
  steady: { minSuccessfulRps: 39.5, minSuccessFraction: .995, maxP95Ms: 50, maxP99Ms: 250 },
  'delete-pod': { maxErrorFraction: .01, maxRecoveryMs: 15_000 },
  rollout: { maxErrorFraction: .10, maxRecoveryMs: 18_000 },
  rollback: { maxErrorFraction: .10, maxRecoveryMs: 18_000 },
  'database-unavailable': { maxRecoveryMs: 120_000 },
};

export async function verifyReplicas({ k, json, sql, rollout, portForward, gateway, command, patch, fixture, output, full, workerPower }) {
  const options = { rate: full ? 40 : 10, seconds: full ? 30 : 8, timeoutMs: 2000,
    maxInFlight: full ? 128 : 64, maxMissedFraction: full ? .005 : 0 };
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
  const evidence = { options, warmupSeconds, profile: workerPower ? 'multi-worker' : 'single-node',
    budgets: full ? budgets : null, keepAlive: { clientToGateway: true, gatewayToBackend: false },
    cache: 'Retained dataset with repeated warmup; no cache flush.', nodes, gatewayImages, runs: {}, budgetFailures: [] };
  const save = (file, value) => writeFileSync(resolve(output, file), JSON.stringify(value, null, 2));
  const metricOrigins = new Map();
  mkdirSync(output, { recursive: true });
  sql(seedSQL(fixture));
  if (workerPower) await placeWorkers(patch, rollout);

  async function snapshot(pod) {
    const { uid, name } = pod.metadata;
    async function scrape() {
      if (!metricOrigins.has(uid)) metricOrigins.set(uid, portForward(`pod/${name}`, 9090));
      const metrics = await metricOrigins.get(uid);
      const response = await fetch(`${metrics}/metrics`, { signal: AbortSignal.timeout(3000) });
      assert.equal(response.status, 200);
      const body = await response.text();
      const scalar = metric => Number(body.match(new RegExp(`^${metric} (\\S+)$`, 'm'))?.[1]);
      const requestCounters = [...body.matchAll(/^shop_http_requests_total\{[^\n]*route="\/api\/[^"]*"[^\n]*status="([^"]*)"[^\n]*\} (\S+)$/gm)];
      return {
        requests: requestCounters.reduce((sum, match) => sum + Number(match[2]), 0),
        successful: requestCounters.filter(match => match[1] === '200').reduce((sum, match) => sum + Number(match[2]), 0),
        cpuSeconds: scalar('process_cpu_seconds_total'), rssBytes: scalar('process_resident_memory_bytes'),
      };
    }
    return async () => {
      try {
        return await scrape();
      } catch {
        // A restarted worker can retain the Pod UID while losing its stream.
        metricOrigins.delete(uid);
        return scrape();
      }
    };
  }

  async function processSamples(ready) {
    return Promise.all(ready.map(async pod => {
      const read = await snapshot(pod);
      return { pod: pod.metadata.name, uid: pod.metadata.uid, ...(await read()) };
    }));
  }

  async function run(name, action, settings = options, verifyMeasurement) {
    const warmup = await generateLoad(origin, { ...options, seconds: warmupSeconds });
    save(`${name}-warmup.json`, warmup);
    const ready = pods();
    const before = await processSamples(ready);
    const measured = await generateLoad(origin, settings, action);
    save(`${name}.json`, measured.samples);
    const after = await processSamples(action ? pods() : ready);
    const replicas = ready.map((pod, index) => {
      const { image, imageID } = pod.status.containerStatuses[0];
      return {
        name: pod.metadata.name, uid: pod.metadata.uid, image, imageID,
        resources: pod.spec.containers[0].resources,
        node: pod.spec.nodeName,
        successfulRequestDelta: action ? null : after[index].successful - before[index].successful,
        cpuSecondsDelta: action ? null : after[index].cpuSeconds - before[index].cpuSeconds,
        rssBytesBefore: before[index]?.rssBytes, rssBytesAfter: action ? null : after[index]?.rssBytes,
      };
    });
    const firstError = measured.samples.find(sample => sample.error || sample.status !== 200);
    const lastError = measured.samples.findLast(sample => sample.error || sample.status !== 200);
    const sustainedRecovery = lastError && measured.samples.find(sample => sample.dueMs > lastError.dueMs && !sample.error && sample.status === 200);
    const result = { ...measured.summary, settings, replicas, processSamples: { before, after },
      firstErrorMs: firstError?.launchedMs ?? null,
      lastErrorMs: lastError?.launchedMs ?? null, sustainedRecoveryMs: sustainedRecovery?.launchedMs ?? null,
      actionStartedMs: measured.actionStartedMs, actionFinishedMs: measured.actionFinishedMs,
      actionResult: measured.actionResult,
      actionError: measured.actionError?.message ?? null };
    evidence.runs[name] = result;
    save('summary.json', evidence);
    if (measured.actionError) throw measured.actionError;
    const maxMissedSlots = Math.floor(measured.summary.offered * (settings.maxMissedFraction ?? 0));
    assert.ok(measured.summary.generator.missedSlots <= maxMissedSlots, `${name}: load generator missed too many slots`);
    verifyMeasurement?.(measured);
    if (!action) {
      if (!full) assert.equal(measured.summary.successful, measured.summary.offered, `${name}: steady-state requests failed`);
      assert.ok(replicas.length && replicas.every(pod => pod.successfulRequestDelta > 0), `${name}: expected traffic on each ready replica`);
      assert.ok(replicas.every(pod => Number.isFinite(pod.cpuSecondsDelta) && Number.isFinite(pod.rssBytesAfter)),
        `${name}: missing process resource metrics`);
    }
    if (full && !action) {
      const { minSuccessfulRps, minSuccessFraction, maxP95Ms, maxP99Ms } = budgets.steady;
      if (result.successfulRps < minSuccessfulRps) evidence.budgetFailures.push(`${name}: successful throughput under budget`);
      if (result.successful / result.offered < minSuccessFraction) evidence.budgetFailures.push(`${name}: success rate under budget`);
      if (result.latencyMs.p95 > maxP95Ms) evidence.budgetFailures.push(`${name}: p95 over budget`);
      if (result.latencyMs.p99 > maxP99Ms) evidence.budgetFailures.push(`${name}: p99 over budget`);
    }
    if (full && budgets[name]?.maxRecoveryMs) {
      const { maxErrorFraction, maxRecoveryMs } = budgets[name];
      if (maxErrorFraction !== undefined && (result.offered - result.successful) / result.offered > maxErrorFraction) {
        evidence.budgetFailures.push(`${name}: errors over budget`);
      }
      if (lastError && (!sustainedRecovery || sustainedRecovery.launchedMs - measured.actionStartedMs > maxRecoveryMs)) {
        evidence.budgetFailures.push(`${name}: recovery exceeded budget or measurement window`);
      }
    }
    if (full) save('summary.json', evidence);
    return result;
  }

  async function readyNames(service) {
    const { items } = JSON.parse(await command(['get', 'endpointslices', '-l',
      `kubernetes.io/service-name=${service}`, '-o', 'json']));
    return items.flatMap(slice => slice.endpoints).filter(endpoint => endpoint.conditions.ready)
      .map(endpoint => endpoint.targetRef?.name);
  }
  const waitForEndpoints = (service, count, timeoutMs) =>
    waitFor(`${service} did not converge to ${count} ready endpoints`,
      async () => (await readyNames(service)).length === count, timeoutMs);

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
    await checkDrain({ command, origin, pods, save, rollout });
    await checkReadiness({ patch, command, run, snapshot, readyNames, pods, rollout });
  }
  if (workerPower) await checkWorker({ run, pods, readyNames, workerPower });
  console.log(`Replica experiment evidence: ${output}`);
  assert.deepEqual(evidence.budgetFailures, [], 'replica performance budgets failed');
}
