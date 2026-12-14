import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import test from 'node:test';
import { generateLoad, seedSQL, themeIds } from './replica-load.mjs';

test('seed IDs and SQL are deterministic and safe for apostrophes', () => {
  const fixture = { site: '127.0.0.1', author: "O'Brien", description: '', version: '1', rules: [] };
  const sql = seedSQL(fixture);
  assert.equal(sql, seedSQL(fixture));
  assert.equal(new Set(themeIds).size, 60);
  assert.match(sql, /O''Brien/);
  assert.match(sql, /ON CONFLICT \(id\) DO NOTHING/);
  for (const id of themeIds) assert.ok(sql.includes('(' + id + ','));
});

test('load reports offered slots, HTTP errors, timeouts and connection reuse', async () => {
  const server = createServer((request, response) => {
    if (request.url.endsWith('/download')) return;
    if (!request.url.includes('?')) response.statusCode = 503;
    response.end('{}');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  try {
    const run = await generateLoad('http://127.0.0.1:' + server.address().port,
      { rate: 10, seconds: 1, timeoutMs: 200, maxInFlight: 4 });
    assert.equal(run.summary.offered, 10);
    assert.equal(run.summary.successful, 6);
    assert.equal(run.summary.errors['http-503'], 3);
    assert.equal(run.summary.errors.ABORT_ERR, 1);
    assert.equal(run.summary.generator.missedSlots, 0);
    assert.ok(run.summary.generator.reusedConnections > 0);
    assert.ok(run.summary.latencyMs.p99 >= run.summary.latencyMs.p50);
  } finally {
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
});
