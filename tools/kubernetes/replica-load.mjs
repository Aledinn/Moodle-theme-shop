import assert from 'node:assert/strict';
import { Agent, get } from 'node:http';
import { performance, monitorEventLoopDelay } from 'node:perf_hooks';
import { setTimeout as delay } from 'node:timers/promises';

export const themeIds = Array.from({ length: 60 }, (_, index) => String(9007199254741000n + BigInt(index)));

export function seedSQL(fixture) {
  const quote = value => "'" + value.replaceAll("'", "''") + "'";
  const rows = themeIds.map((id, index) => {
    const values = [`Replica Load Theme ${index + 1}`, fixture.site, fixture.author, fixture.description,
      fixture.version, JSON.stringify(fixture.rules)].map(quote);
    return `(${id},${values.join(',')})`;
  });
  return `INSERT INTO themes (id,name,site,author,description,version,rules)
    VALUES ${rows.join(',\n')} ON CONFLICT (id) DO NOTHING;`;
}

export async function generateLoad(origin, { rate, seconds, timeoutMs, maxInFlight, actionAtSeconds = Math.floor(seconds / 3) }, onStart) {
  assert.ok(Number.isInteger(rate) && rate > 0 && rate <= 500);
  assert.ok(Number.isInteger(seconds) && seconds > 0 && seconds <= 180);
  const target = new URL(origin);
  assert.equal(target.hostname, '127.0.0.1');
  const agent = new Agent({ keepAlive: true, maxSockets: maxInFlight });
  const samples = [];
  const pending = new Set();
  const loop = monitorEventLoopDelay({ resolution: 10 });
  const initialCPU = process.cpuUsage();
  const start = performance.now();
  let peakInFlight = 0;
  let reusedConnections = 0;
  let action;
  let actionStartedMs;
  let actionFinishedMs;
  let actionResult;
  loop.enable();
  try {
    for (let index = 0; index < rate * seconds; index++) {
      const dueMs = index * 1000 / rate;
      const waitMs = dueMs - (performance.now() - start);
      if (waitMs > 0) await delay(waitMs);
      if (index === rate * actionAtSeconds && onStart) {
        actionStartedMs = performance.now() - start;
        const elapsedMs = () => performance.now() - start;
        action = Promise.resolve().then(() => onStart(elapsedMs))
          .then(result => { actionResult = result; return null; }, error => error)
          .finally(() => { actionFinishedMs = performance.now() - start; });
      }
      const launchedMs = performance.now() - start;
      const id = themeIds[Math.floor(index / 10) % themeIds.length];
      const route = index % 10 < 6 ? 'catalog' : index % 10 < 9 ? 'detail' : 'download';
      const path = route === 'catalog' ? '/api/themes?limit=12' : `/api/themes/${id}${route === 'download' ? '/download' : ''}`;
      const sample = { route, path, dueMs, launchedMs, status: null, error: null, latencyMs: null };
      samples.push(sample);
      if (pending.size >= maxInFlight || launchedMs >= seconds * 1000 || launchedMs - dueMs >= Math.max(50, 1000 / rate)) {
        sample.error = 'generator-missed-slot';
        continue;
      }
      const request = new Promise(done => {
        let finished = false;
        const finish = error => {
          if (finished) return;
          finished = true;
          sample.error = error?.code || error?.name || null;
          sample.latencyMs = performance.now() - start - launchedMs;
          done();
        };
        const req = get(new URL(path, target), { agent, signal: AbortSignal.timeout(timeoutMs) }, response => {
          sample.status = response.statusCode;
          if (req.reusedSocket) reusedConnections++;
          response.on('error', finish);
          response.on('end', () => finish());
          response.resume();
        });
        req.on('error', finish);
      });
      pending.add(request);
      peakInFlight = Math.max(peakInFlight, pending.size);
      void request.then(() => pending.delete(request));
    }
    await Promise.all(pending);
  } finally {
    loop.disable();
    agent.destroy();
  }
  const elapsedSeconds = Math.max(seconds, (performance.now() - start) / 1000);
  const cpu = process.cpuUsage(initialCPU);
  const sent = samples.filter(sample => sample.latencyMs !== null);
  const successful = sent.filter(sample => !sample.error && sample.status === 200);
  const latencies = sent.map(sample => sample.latencyMs).sort((a, b) => a - b);
  const percentile = p => latencies[Math.ceil(latencies.length * p) - 1] ?? null;
  const errors = {};
  for (const sample of samples) {
    const error = sample.error || (sample.status !== 200 && `http-${sample.status}`);
    if (error) errors[error] = (errors[error] || 0) + 1;
  }
  return {
    samples,
    actionError: await action,
    actionStartedMs,
    actionFinishedMs,
    actionResult,
    summary: {
      offered: samples.length, sent: sent.length, successful: successful.length, elapsedSeconds,
      achievedRps: sent.length / elapsedSeconds, successfulRps: successful.length / elapsedSeconds,
      errors, latencyMs: { p50: percentile(.5), p95: percentile(.95), p99: percentile(.99) },
      generator: { peakInFlight, reusedConnections, missedSlots: samples.length - sent.length,
        cpuUserMicros: cpu.user, cpuSystemMicros: cpu.system, rssBytes: process.memoryUsage.rss(),
        eventLoopP99Ms: loop.percentile(99) / 1e6 },
    },
  };
}
