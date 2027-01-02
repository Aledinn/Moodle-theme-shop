import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { randomBytes, randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { setTimeout } from "node:timers/promises";
import { chromium } from "playwright";

const root = fileURLToPath(new URL("../../../", import.meta.url));
const project = `moodle-shop-check-${randomUUID().slice(0, 8)}`;
const args = ["compose", "-f", "compose.local.yml", "-p", project];
let accountOrigin = "";
const testAbuseKey = randomBytes(32).toString("base64");
function compose(command, { input, capture = false } = {}) {
  return execFileSync("docker", [...args, ...command], {
    cwd: root,
    env: {
      ...process.env, WEB_PORT: "0", SHOP_PUBLIC_ORIGIN: accountOrigin,
      SHOP_LOCAL_REGISTRATION: String(!!accountOrigin),
      SHOP_ABUSE_KEY: accountOrigin ? testAbuseKey : "",
      SHOP_LIMIT_MAIL_IP: "200",
      SHOP_LIMIT_PROOF_IP: "200",
      SHOP_LIMIT_AUTH_IP: "200",
      SHOP_LIMIT_AUTH_NEW_ACCOUNT: "60",
      SHOP_LIMIT_AUTH_ACCOUNT: "60",
      SHOP_LIMIT_REGISTER_IP: "100",
      // The setup exercises many unrelated account settings before comments.
      // Keep dedicated limiter assertions in the focused integration tests.
      SHOP_LIMIT_MAIL_ACCOUNT: "60",
      SHOP_LIMIT_MAIL_NEW_ACCOUNT: "60",
      SHOP_LIMIT_PROOF_ACCOUNT: "60",
      SHOP_LIMIT_PROOF_NEW_ACCOUNT: "60",
      SHOP_LIMIT_LOGIN_NEW_ACCOUNT: "60",
      SHOP_LIMIT_COMMUNITY_IP: "200",
      SHOP_LIMIT_COMMUNITY_ACCOUNT: "60",
      SHOP_LIMIT_COMMUNITY_NEW_ACCOUNT: "60",
      SHOP_LIMIT_WRITE_IP: "200",
      SHOP_LIMIT_WRITE_ACCOUNT: "60",
      SHOP_LIMIT_WRITE_NEW_ACCOUNT: "60",
      SHOP_RECOVERY_SMTP_ADDR: accountOrigin ? "mailpit:1025" : "",
      SHOP_RECOVERY_SMTP_FROM: accountOrigin ? "shop@example.test" : "",
    },
    input,
    encoding: "utf8",
    stdio: capture ? ["pipe", "pipe", "inherit"] : ["pipe", "inherit", "inherit"],
    timeout: 600_000,
  });
}

let browser;
let page;
const clockOffsetError = "remote wall time is too far ahead";
try {
  for (let attempt = 0; ; attempt++) {
    try {
      compose(["up", "--build", "--wait", "--wait-timeout", "180"]);
      break;
    } catch (error) {
      const bootstrapLog = compose(["logs", "--no-color", "--tail=20", "bootstrap"], { capture: true });
      if (attempt === 2 || !bootstrapLog.includes(clockOffsetError)) throw error;
      console.warn("CockroachDB rejected a clock offset during bootstrap. Retrying the disposable stack.");
      await setTimeout(2000);
    }
  }
  const port = compose(["port", "web", "8080"], { capture: true }).trim().split(":").at(-1);
  const origin = `http://127.0.0.1:${port}`;
  const get = (path, options) => fetch(`${origin}${path}`, { signal: AbortSignal.timeout(15_000), ...options });
  const empty = await get("/api/themes?limit=12");
  assert.equal(empty.status, 200);
  assert.deepEqual(await empty.json(), { items: [], nextCursor: null }, "fresh volume starts empty");

  const fixture = JSON.parse(await readFile(new URL("../../../contracts/theme/fixtures/valid/editor-export.json", import.meta.url), "utf8"));
  // Exercise the documented fresh-checkout seeder, scoped to this test project.
  for (let seed = 0; seed < 2; seed++) {
    for (let attempt = 0; ; attempt++) {
      try {
        const output = execFileSync(process.execPath, [fileURLToPath(new URL('../../../tools/seed-local-theme.mjs', import.meta.url))], {
          cwd: root,
          env: { ...process.env, COMPOSE_PROJECT_NAME: project, WEB_PORT: '0' },
          encoding: "utf8",
          timeout: 30_000,
        });
        process.stdout.write(output);
        break;
      } catch (error) {
        if (attempt === 2 || !error.stderr?.includes(clockOffsetError)) throw error;
        console.warn("CockroachDB rejected a clock offset during seeding. Retrying the idempotent insert.");
        await setTimeout(2000);
      }
    }
  }
  const id = "9007199254740993";
  const catalog = await (await get("/api/themes?limit=1")).json();
  assert.equal(catalog.items[0].id, id);
  assert.equal(catalog.nextCursor, null, 'repeated seeding keeps one sample');
  const download = await get(`/api/themes/${id}/download`);
  assert.equal(download.status, 200);
  assert.match(download.headers.get("content-type"), /application\/json/);
  assert.match(download.headers.get("content-disposition"), new RegExp(`theme-${id}\\.json`));
  const bytes = Buffer.from(await download.arrayBuffer());
  assert.deepEqual(JSON.parse(bytes), fixture);

  for (const [path, status] of [["/api/themes?limit=0", 400], ["/api/themes/0", 404], ["/api/themes/0/download", 404]]) {
    const response = await get(path, { headers: { Accept: "text/html" } });
    assert.equal(response.status, status, path);
    assert.match(response.headers.get("content-type"), /application\/json/);
    assert.ok((await response.json()).error);
  }
  for (const path of ["/assets/missing.js", "/assets/missing", "/design/missing", "/missing.css", "/themes/missing.js"]) {
    assert.equal((await get(path, { headers: { Accept: "text/html" } })).status, 404, path);
  }
  assert.equal((await get("/themes/123", { headers: { Accept: "application/json" } })).status, 404);
  assert.equal((await get("/themes/123", { method: "POST", headers: { Accept: "text/html" } })).status, 404);

  browser = await chromium.launch();
  page = await browser.newPage();
  await page.context().tracing.start({ screenshots: true, snapshots: true });
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(origin);
  await page.getByRole("link", { name: fixture.name, exact: true }).waitFor();
  await page.goto(`${origin}/themes/${id}`);
  await page.getByRole("heading", { name: fixture.name, exact: true }).waitFor();
  await page.reload();
  await page.getByRole("heading", { name: fixture.name, exact: true }).waitFor();
  const downloading = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download theme JSON", exact: true }).click();
  const file = await downloading;
  assert.equal(file.suggestedFilename(), `theme-${id}.json`);
  assert.equal(await file.failure(), null);
  assert.deepEqual(await readFile(await file.path()), bytes);
  await page.getByText('Import downloaded JSON', { exact: false }).first().waitFor();
  assert.deepEqual(errors, []);

  // Download from the actual container API and import into a real unpacked MV3
  // extension on a separate, explicitly compatible 127.0.0.1 Moodle fixture.
  execFileSync(process.execPath, [fileURLToPath(new URL('extension-shop.mjs', import.meta.url))], {
    cwd: fileURLToPath(new URL('../', import.meta.url)),
    env: { ...process.env, FLOW_SHOP_URL: origin },
    stdio: 'inherit',
    timeout: 180_000,
  });

  execFileSync(process.execPath, [fileURLToPath(new URL("browser-smoke.mjs", import.meta.url))], {
    cwd: fileURLToPath(new URL("../", import.meta.url)),
    env: { ...process.env, WEB_URL: origin },
    stdio: "inherit",
    timeout: 120_000,
  });

  // Probe Go directly on the Compose network; these operational endpoints are
  // intentionally separate from the browser's /api routing.
  const probe = (path) => compose(['exec', '-T', 'web', 'sh', '-c',
    `wget -T 8 -S -O /dev/null http://backend:8080/${path} 2>&1 || true`], { capture: true });
  assert.match(probe('ready'), /HTTP\/1\.1 200/);
  compose(['pause', 'db']);
  try {
    const start = Date.now();
    assert.match(probe('ready'), /HTTP\/1\.1 503/, 'stalled database is not ready');
    assert.ok(Date.now() - start < 7000, 'readiness failure is bounded');
    assert.match(probe('health'), /HTTP\/1\.1 200/, 'liveness survives database loss');
  } finally {
    compose(['unpause', 'db']);
  }
  let ready = false;
  for (let attempt = 0; attempt < 30; attempt++) {
    if (/HTTP\/1\.1 200/.test(probe('ready'))) { ready = true; break; }
    await setTimeout(1000);
  }
  assert.ok(ready, 'readiness recovers without restarting Go');

  // Recreating Go exercises Docker DNS resolution as well as outage behavior.
  compose(["stop", "backend"]);
  assert.ok([502, 504].includes((await get("/api/themes")).status), "API outage stays a gateway error");
  assert.equal((await get("/themes/123", { headers: { Accept: "text/html" } })).status, 200);
  await page.reload();
  await page.getByRole('alert').waitFor();
  assert.equal(await page.getByRole('button', { name: 'Download theme JSON', exact: true }).count(), 0);
  compose(["up", "-d", "--no-deps", "--force-recreate", "backend"]);
  let recovered = false;
  for (let attempt = 0; attempt < 30; attempt++) {
    if ((await get("/api/themes?limit=1")).status === 200) { recovered = true; break; }
    await setTimeout(1000);
  }
  assert.ok(recovered, "API recovers after container replacement without restarting Nginx");
  await page.getByRole('button', { name: 'Try again', exact: true }).click();
  await page.getByRole('heading', { name: fixture.name, exact: true }).waitFor();
  // Enable local-only registration on this same disposable stack.
  accountOrigin = `http://localhost:${port}`;
  compose(["up", "-d", "mailpit"]);
  const mailPort = compose(["port", "mailpit", "8025"], { capture: true }).trim().split(":").at(-1);
  compose(["up", "-d", "--no-deps", "--force-recreate", "backend"]);
  let consecutiveReady = 0;
  for (let attempt = 0; attempt < 30; attempt++) {
    const response = await fetch(`${accountOrigin}/api/account/state`, { signal: AbortSignal.timeout(15_000) });
    if (response.ok && (await response.json()).registration) {
      consecutiveReady++;
      if (consecutiveReady === 3) break;
    } else {
      consecutiveReady = 0;
    }
    await setTimeout(1000);
  }
  assert.equal(consecutiveReady, 3, "local account registration is consistently ready after backend replacement");
  execFileSync(process.execPath, [fileURLToPath(new URL("accounts-browser.mjs", import.meta.url))], {
    cwd: fileURLToPath(new URL("../", import.meta.url)),
    env: { ...process.env, WEB_URL: accountOrigin, COMPOSE_PROJECT_NAME: project, SHOP_MAIL_URL: `http://127.0.0.1:${mailPort}` },
    stdio: "inherit",
    timeout: 120_000,
  });
  const retainedDownload = await get(`/api/themes/${id}/download`);
  assert.equal(retainedDownload.status, 200);
  assert.deepEqual(JSON.parse(await retainedDownload.text()), fixture);
  console.log(`Container smoke passed: ${project}; fresh DB, catalog, details refresh, download, errors, assets, outage and recovery.`);
} catch (error) {
  await mkdir(".cache/ci", { recursive: true });
  try {
    await writeFile(".cache/ci/containers.log", compose(["logs", "--no-color", "--tail=150"], { capture: true }));
    await page?.screenshot({ path: ".cache/ci/container-failure.png", fullPage: true });
    await page?.context().tracing.stop({ path: ".cache/ci/container-trace.zip" });
  } catch (diagnosticError) {
    console.error("Could not collect all container diagnostics:", diagnosticError);
  }
  throw error;
} finally {
  await browser?.close();
  // Only this invocation's randomly named project and volume are removed.
  compose(["--profile", "recovery-mail", "down", "--volumes"]);
}
