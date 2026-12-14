import assert from 'node:assert/strict';
import { setTimeout as delay } from 'node:timers/promises';

export async function waitFor(description, check, timeoutMs = 45_000) {
  const end = performance.now() + timeoutMs;
  do {
    const value = await check();
    if (value) return value;
    await delay(500);
  } while (performance.now() < end);
  throw new Error(description);
}

export async function checkReadiness({ patch, command, run, snapshot, readyNames, pods, rollout }) {
  const gate = 'experiment.moodle-shop.test/ready';
  const setGate = (name, status) => patch('pod', name, { status: { conditions: [{ type: gate, status }] } }, true);
  await patch('deployment', 'backend', { spec: { template: { spec: { readinessGates: [{ conditionType: gate }] } } } });
  await waitFor('gated deployment did not get two ready replicas', async () => {
    const { items } = JSON.parse(await command(['get', 'pods', '-l', 'app=backend', '-o', 'json']));
    const gated = items.filter(pod => !pod.metadata.deletionTimestamp && pod.spec.readinessGates?.some(value => value.conditionType === gate));
    for (const pod of gated) {
      if (!pod.status.conditions?.some(condition => condition.type === gate && condition.status === 'True')) {
        await setGate(pod.metadata.name, 'True');
      }
    }
    return gated.length === 2 && gated.every(pod =>
      pod.status.conditions?.some(condition => condition.type === 'Ready' && condition.status === 'True'));
  });
  rollout('deployment/backend');
  const [victim, peer] = pods();
  const target = victim.metadata.name;
  const survivor = peer.metadata.name;
  await waitFor('both gated replicas did not enter the Service', async () => (await readyNames('backend')).length === 2);
  const [targetMetrics, peerMetrics] = await Promise.all([snapshot(victim), snapshot(peer)]);
  await run('readiness-loss', async elapsedMs => {
    await setGate(target, 'False');
    try {
      await waitFor('readiness loss did not remove the target endpoint', async () => {
        const names = await readyNames('backend');
        return names.length === 1 && names[0] === survivor;
      });
      const endpointRemovedMs = elapsedMs();
      // Capture routing after EndpointSlice propagation and require a clean
      // sustained traffic window before the target's readiness is restored.
      await delay(2000);
      const [targetBefore, peerBefore] = await Promise.all([targetMetrics(), peerMetrics()]);
      const observedFromMs = elapsedMs();
      await delay(10_000);
      const [targetAfter, peerAfter] = await Promise.all([targetMetrics(), peerMetrics()]);
      return { target, survivor, endpointRemovedMs, observedFromMs, observedUntilMs: elapsedMs(),
        targetRequests: targetAfter.requests - targetBefore.requests,
        survivorRequests: peerAfter.requests - peerBefore.requests };
    } finally {
      await setGate(target, 'True');
    }
  }, undefined, ({ samples, actionResult }) => {
    const { observedUntilMs, targetRequests, survivorRequests } = actionResult;
    const window = samples.filter(sample => sample.dueMs >= observedUntilMs - 5000 && sample.dueMs < observedUntilMs);
    assert.ok(window.length >= 200 && window.every(sample => sample.status === 200 && !sample.error),
      'expected five seconds of successful traffic before restoring readiness');
    assert.equal(targetRequests, 0, 'unready target received successful Service-routed traffic after convergence');
    assert.ok(survivorRequests > 0, 'expected Service traffic at the peer after convergence');
  });
  await waitFor('both endpoints did not recover after readiness loss', async () => (await readyNames('backend')).length === 2);
  await run('readiness-restored');
}

export async function checkDrain({ command, origin, pods, save, rollout }) {
  const start = performance.now();
  let completedMs;
  const pending = fetch(origin + '/api/replica-experiment/drain', { signal: AbortSignal.timeout(12_000) })
    .then(async response => ({ status: response.status, ...(response.ok ? await response.json() : {}) }))
    .then(result => ({ ...result, completedMs: completedMs = performance.now() - start }),
      error => ({ error: error.message, completedMs: completedMs = performance.now() - start }));
  let target;
  let deletionRequestedMs;
  let terminatingMs;
  try {
    const candidates = pods();
    target = await waitFor('no pod accepted the in-flight drain request', async () => {
      const logs = await Promise.all(candidates.map(pod => command(['logs', pod.metadata.name, '--tail=100'])));
      return candidates[logs.findIndex(log => log.includes('replica experiment drain started'))]?.metadata.name;
    }, 5000);
    deletionRequestedMs = performance.now() - start;
    await command(['delete', 'pod', target, '--wait=false']);
    terminatingMs = await waitFor('the pod did not enter termination before the request finished', async () => {
      const pod = JSON.parse(await command(['get', 'pod', target, '--ignore-not-found', '-o', 'json']) || 'null');
      return pod?.metadata.deletionTimestamp && performance.now() - start;
    }, 4000);
    assert.equal(completedMs, undefined, 'drain request completed before observing termination');
  } finally {
    const result = await pending;
    save('drain.json', { target, deletionRequestedMs, terminatingMs, ...result });
  }
  const result = await pending;
  assert.equal(result.status, 200, 'the request accepted before deletion did not drain successfully');
  assert.equal(result.pod, target);
  assert.equal(result.terminationObserved, true, 'the API did not observe SIGTERM before completing the request');
  rollout('deployment/backend');
}

export async function placeWorkers(patch, rollout) {
  await patch('deployment', 'backend', { spec: { template: { spec: {
    nodeSelector: { 'shop-replica-worker': 'true' },
    tolerations: [{ key: 'shop-replica-worker', operator: 'Equal', value: 'true', effect: 'NoSchedule' }],
    affinity: { podAntiAffinity: { requiredDuringSchedulingIgnoredDuringExecution: [{
      labelSelector: { matchLabels: { app: 'backend' } }, topologyKey: 'kubernetes.io/hostname',
    }] } },
  } } } });
  rollout('deployment/backend');
}

export async function checkWorker({ run, pods, readyNames, workerPower }) {
  const [victim, survivor] = pods();
  const node = victim.spec.nodeName;
  assert.notEqual(node, survivor.spec.nodeName, 'worker loss requires replicas on different workers');
  await run('worker-loss', async elapsedMs => {
    let endpointRemovedMs;
    let restartRequestedMs;
    await workerPower('stop', node);
    try {
      await waitFor('worker loss did not remove the affected endpoint', async () => {
        const names = await readyNames('backend');
        return names.length === 1 && names[0] === survivor.metadata.name;
      }, 100_000);
      endpointRemovedMs = elapsedMs();
      // EndpointSlice updates precede node-local proxy convergence. Keep the
      // worker down and validate a sustained window at the end of the hold.
      await delay(10_000);
    } finally {
      restartRequestedMs = elapsedMs();
      await workerPower('start', node);
    }
    await waitFor('restarted worker did not rejoin the Service', async () => (await readyNames('backend')).length === 2, 60_000);
    const endpointsRecoveredMs = elapsedMs();
    await delay(2000);
    return { node, survivor: survivor.spec.nodeName, endpointRemovedMs, restartRequestedMs, endpointsRecoveredMs, recoveredMs: elapsedMs() };
  }, { rate: 10, seconds: 180, actionAtSeconds: 5, maxInFlight: 64, timeoutMs: 2000, maxMissedFraction: .01 }, ({ samples, actionResult }) => {
    const { restartRequestedMs, recoveredMs } = actionResult;
    const survived = samples.filter(sample => sample.dueMs >= restartRequestedMs - 5000 && sample.dueMs < restartRequestedMs);
    assert.ok(survived.length >= 50 && survived.every(sample => sample.status === 200 && !sample.error),
      'expected five seconds of successful traffic to the surviving worker before restart');
    const recovered = samples.filter(sample => sample.dueMs >= recoveredMs && sample.dueMs < recoveredMs + 5000);
    assert.ok(recovered.length >= 50 && recovered.every(sample => sample.status === 200 && !sample.error),
      'expected five seconds of successful traffic after both workers recovered');
  });
  await run('worker-recovered');
}
