import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { setTimeout } from "node:timers/promises";
import { chromium } from "playwright";

const project = process.env.COMPOSE_PROJECT_NAME;
const origin = process.env.WEB_URL;
if (!project || !/^(?:moodle-shop-check-[a-z0-9]+|shop-issue[0-9]+)$/.test(project) ||
    !/^http:\/\/localhost:\d+$/.test(origin ?? "")) {
  throw new Error("Run the account check against the isolated local container smoke stack.");
}
const root = fileURLToPath(new URL("../../../", import.meta.url));

function compose(args) {
  return execFileSync("docker", ["compose", "-f", "compose.local.yml", "-p", project, ...args], {
    cwd: root, encoding: "utf8", timeout: 15_000,
  });
}
function sql(statement) {
  const args = ["exec", "-T", "db", "cockroach", "sql", "--insecure", "--database=mydb", "--format=tsv", "--execute", statement];
  try {
    return compose(args).trim();
  } catch (error) {
    // Docker Desktop can briefly move its clock backward. Retry only
    // idempotent fixture SQL after this specific local clock error.
    if (process.platform !== "win32" || !String(error.stderr).includes("remote wall time is too far ahead")) throw error;
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1000);
    return compose(args).trim();
  }
}

async function request(page, path, status, { method = "POST", data, headers = {} } = {}) {
  
  const response = await page.request.fetch(`${origin}/api/account/${path}`, {
    method, data, headers: { Origin: origin, ...headers }, timeout: 10_000,
  });
  assert.equal(response.status(), status, `${method} ${path}`);
  return status === 200 ? response.json() : undefined;
}

function state(page) {
  return request(page, "state", 200, { method: "GET" });
}

async function authenticator(cdp) {
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2", transport: "internal", hasResidentKey: true,
      hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true,
    },
  });
  return authenticatorId;
}

async function client(page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  return { cdp, id: await authenticator(cdp) };
}

async function credential(page, options, create = false) {
  return page.evaluate(async ({ publicKey, create }) => {
    const signal = AbortSignal.timeout(10_000);
    const key = create
      ? await navigator.credentials.create({ signal, publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(publicKey) })
      : await navigator.credentials.get({ signal, publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(publicKey) });
    return key.toJSON();
  }, { ...options, create });
}

async function fillAndSign(page, nickname, name) {
  await page.getByLabel("Nickname", { exact: true }).fill(nickname);
  if (name === "Create account") {
    const acceptance = page.getByRole("checkbox", { name: /I accept the Terms/ });
    assert.equal(await acceptance.isChecked(), false);
    await acceptance.focus();
    await page.keyboard.press("Space");
  }
  await page.getByRole("button", { name, exact: true }).click();
}

const browser = await chromium.launch();
try {
  const alice = await browser.newPage({ viewport: { width: 320, height: 800 } });
  alice.setDefaultTimeout(10_000);
  const aliceDevice = await client(alice);
  const agreement = (await state(alice)).agreement;
  assert.equal(agreement, "2027-01-02");
  const bob = await browser.newPage();
  const bobDevice = await client(bob);

  // The account UI is reachable by keyboard from the catalog.
  await alice.goto(origin);
  const accountLink = alice.getByRole("link", { name: "Account", exact: true });
  await accountLink.focus();
  await alice.keyboard.press("Enter");
  await alice.getByRole("heading", { name: "Account", exact: true }).waitFor();
  assert.ok(await alice.evaluate(() => document.documentElement.scrollWidth <= innerWidth));

  for (const [path, title] of [["terms", "Terms of Use"], ["privacy", "Privacy Notice"], ["content-rules", "Content Rules"]]) {
    await alice.goto(`${origin}/${path}`);
    await alice.getByRole("heading", { name: title, exact: true }).waitFor();
    assert.ok(await alice.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  await alice.goto(`${origin}/account`);
  await fillAndSign(alice, "BrowserAlice", "Create account");
  await alice.getByText("Signed in as").waitFor();
  assert.equal((await state(alice)).profile.nickname, "BrowserAlice");
  const sessionCookie = (await alice.context().cookies()).find(({ name }) => name === "shop-session");
  assert.ok(sessionCookie.httpOnly);
  assert.equal(sessionCookie.sameSite, "Strict");
  assert.equal(sessionCookie.path, "/");

  await request(bob, "register/begin", 400, { data: { nickname: "Missing" } });
  await request(bob, "register/begin", 400, { data: { nickname: "Declined", accepted: false, agreement } });
  await request(bob, "register/begin", 400, { data: { nickname: "Stale", accepted: true, agreement: "2026-12-21-draft1" } });
  assert.match(sql("SELECT version FROM shop_agreements WHERE account_id IN (SELECT id FROM shop_accounts WHERE nickname='BrowserAlice') AND accepted_at <= now()"), /2027-01-02/);
  await request(bob, "register/begin", 409, { data: { nickname: "browserALICE", accepted: true, agreement } });
  await request(bob, "register/begin", 400, { data: { nickname: "bad name", accepted: true, agreement } });
  await request(bob, "register/begin", 403, {
    data: { nickname: "BrowserBob", accepted: true, agreement }, headers: { Origin: "http://localhost:9099" },
  });

  // Two valid enrollments for the same nickname can race. Only one commits.
  await bob.goto(`${origin}/account`);
  const rival = await browser.newPage();
  await client(rival);
  await rival.goto(`${origin}/account`);
  const bobOptions = await request(bob, "register/begin", 200, { data: { nickname: "BrowserBob", accepted: true, agreement } });
  const rivalOptions = await request(rival, "register/begin", 200, { data: { nickname: "browserbob", accepted: true, agreement } });
  const bobRegistration = await credential(bob, bobOptions, true);
  const rivalRegistration = await credential(rival, rivalOptions, true);
  await request(bob, "register/finish", 204, { data: bobRegistration });
  await request(rival, "register/finish", 409, { data: rivalRegistration });
  await request(bob, "register/finish", 401, { data: bobRegistration });
  await rival.close();

  const aliceProfile = (await state(alice)).profile;
  const bobProfile = (await state(bob)).profile;
  assert.equal(bobProfile.nickname, "BrowserBob");
  assert.ok(bobProfile.passkeys.every(({ id }) => id !== aliceProfile.passkeys[0].id));
  for (const [path, method, data] of [
    [`passkeys/${aliceProfile.passkeys[0].id}`, "DELETE"],
    [`sessions/${aliceProfile.sessions[0].id}`, "DELETE"],
  ]) {
    await request(bob, path, 404, { method, data });
  }
  await request(bob, "settings/BrowserAlice", 404, { method: "DELETE" });
  await request(bob, "nickname", 400, { method: "PATCH", data: { nickname: "Changed", account: "BrowserAlice" } });
  await request(bob, "nickname", 409, { method: "PATCH", data: { nickname: "browseralice" } });
  await request(alice, `passkeys/${aliceProfile.passkeys[0].id}`, 409, { method: "DELETE" });

  await alice.getByLabel("Nickname", { exact: true }).fill("BrowserAlice2");
  await alice.getByRole("button", { name: "Save nickname" }).click();
  await alice.getByText("Nickname saved.").waitFor();
  assert.equal((await state(alice)).profile.nickname, "BrowserAlice2");
  const aliceOriginal = await aliceDevice.cdp.send("WebAuthn.getCredentials", { authenticatorId: aliceDevice.id });
  await aliceDevice.cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId: aliceDevice.id });
  aliceDevice.id = await authenticator(aliceDevice.cdp);
  await alice.getByRole("button", { name: "Add passkey" }).click();
  await alice.getByText("Passkey added.").waitFor();
  const afterAdd = (await state(alice)).profile;
  assert.equal(afterAdd.passkeys.length, 2);

  // Stale authorization fails even when a valid old session cookie is present.
  sql("UPDATE shop_sessions SET verified_at=now()-INTERVAL '6 minutes' WHERE account_id=(SELECT id FROM shop_accounts WHERE nickname='BrowserAlice2')");
  await request(alice, `passkeys/${aliceProfile.passkeys[0].id}`, 403, { method: "DELETE" });
  await request(alice, "settings", 403, { method: "DELETE" });
  await request(alice, "recovery-email", 403, { method: "PUT", data: { email: "" } });
  await alice.getByRole("button", { name: "Confirm identity with passkey" }).click();
  await alice.getByText("Identity confirmed.").waitFor();
  const oldSession = await browser.newPage();
  await oldSession.context().addCookies([sessionCookie]);
  assert.equal((await state(oldSession)).profile, null);
  await oldSession.close();

  const originalIndex = (await state(alice)).profile.passkeys.findIndex(({ id }) => id === aliceProfile.passkeys[0].id);
  await alice.getByRole("button", { name: `Remove passkey ${originalIndex + 1}` }).click();
  await alice.getByText("Passkey removed.").waitFor();
  const aliceBackup = await aliceDevice.cdp.send("WebAuthn.getCredentials", { authenticatorId: aliceDevice.id });
  const otherSession = await browser.newPage();
  const otherDevice = await client(otherSession);
  await otherDevice.cdp.send("WebAuthn.addCredential", {
    authenticatorId: otherDevice.id, credential: aliceBackup.credentials[0],
  });
  await otherSession.goto(`${origin}/account`);
  await fillAndSign(otherSession, "BROWSERALICE2", "Sign in");
  await otherSession.getByText("Signed in as").waitFor();
  const updatedBackup = await otherDevice.cdp.send("WebAuthn.getCredentials", { authenticatorId: otherDevice.id });
  await aliceDevice.cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId: aliceDevice.id });
  aliceDevice.id = await authenticator(aliceDevice.cdp);
  await aliceDevice.cdp.send("WebAuthn.addCredential", {
    authenticatorId: aliceDevice.id, credential: updatedBackup.credentials[0],
  });
  await alice.reload();
  await alice.getByRole("button", { name: /Revoke session started/ }).click();
  await alice.getByText("Session revoked.").waitFor();
  assert.equal((await state(otherSession)).profile, null);
  await request(otherSession, "nickname", 401, { method: "PATCH", data: { nickname: "Revoked" } });

  const logoutCookie = (await alice.context().cookies()).find(({ name }) => name === "shop-session");
  await alice.getByRole("button", { name: "Sign out", exact: true }).click();
  await alice.getByText("Signed out.").waitFor();
  assert.equal((await state(alice)).profile, null);

  const signedOut = await browser.newPage();
  await signedOut.context().addCookies([logoutCookie]);
  assert.equal((await state(signedOut)).profile, null);
  await signedOut.close();

  // Nickname sign-in only offers the remaining credential after removal.
  const removed = await browser.newPage();
  const removedDevice = await client(removed);
  await removedDevice.cdp.send("WebAuthn.addCredential", {
    authenticatorId: removedDevice.id, credential: aliceOriginal.credentials[0],
  });
  await removed.goto(`${origin}/account`);
  const allowed = await request(removed, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  assert.ok(allowed.publicKey.allowCredentials.every(({ id }) => id !== aliceProfile.passkeys[0].id));
  await removed.close();

  const expired = await request(alice, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  const expiredResponse = await credential(alice, expired);
  sql("UPDATE shop_challenges SET expires_at=now()-INTERVAL '1 second' WHERE purpose='login' AND nickname='BrowserAlice2'");
  await request(alice, "login/finish", 401, { data: expiredResponse });

  const login = await request(alice, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  const assertion = await credential(alice, login);
  const attempts = await Promise.all([0, 1].map(() => alice.request.post(`${origin}/api/account/login/finish`, {
    headers: { Origin: origin }, data: assertion, timeout: 10_000,
  })));
  assert.deepEqual(attempts.map((response) => response.status()).sort(), [204, 401]);

  // A virtual authenticator can sign on another port of the same RP host.
  // The backend must enforce WebAuthn's client origin as well as the HTTP Origin.
  const foreign = `http://localhost:${new URL(origin).port === "65534" ? "65533" : "65534"}`;
  await alice.route(`${foreign}/`, (route) => route.fulfill({ contentType: "text/html", body: "<title>Alternate loopback origin</title>" }));
  await alice.goto(foreign);
  const foreignOptions = await request(alice, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  const foreignAssertion = await credential(alice, foreignOptions);
  await request(alice, "login/finish", 401, { data: foreignAssertion });
  await alice.goto(`${origin}/account`);

  const wrongRP = await request(alice, "register/begin", 200, { data: { nickname: "WrongRPAccount", accepted: true, agreement } });
  const otherOrigin = "http://wrong-rp.localhost";
  await alice.route(`${otherOrigin}/account`, (route) => route.fulfill({ contentType: "text/html", body: "<title>Alternate loopback RP</title>" }));
  await alice.goto(`${otherOrigin}/account`);
  // For a none-attestation registration, isolate the server RP ID check:
  // use authenticator data from a second RP with the configured client origin.
  wrongRP.publicKey.rp.id = "wrong-rp.localhost";
  const wrongRegistration = await credential(alice, wrongRP, true);
  const wrongClient = JSON.parse(Buffer.from(wrongRegistration.response.clientDataJSON, "base64url").toString());
  wrongClient.origin = origin;
  wrongRegistration.response.clientDataJSON = Buffer.from(JSON.stringify(wrongClient)).toString("base64url");
  await request(alice, "register/finish", 401, { data: wrongRegistration });
  assert.match(sql("SELECT count(*) FROM shop_accounts WHERE nickname='WrongRPAccount'"), /\b0$/);

  // Membership is checked again at finish, after a valid credential was created.
  const beforeBan = await request(bob, "login/begin", 200, { data: { nickname: "BrowserBob" } });
  const bannedAssertion = await credential(bob, beforeBan);
  sql("UPDATE shop_accounts SET status='banned' WHERE nickname='BrowserBob'");
  await request(bob, "login/finish", 401, { data: bannedAssertion });
  await request(bob, "login/begin", 401, { data: { nickname: "BrowserBob" } });
  await request(bob, "nickname", 401, { method: "PATCH", data: { nickname: "Banned" } });
  await request(bob, "settings", 401, { method: "DELETE" });
  assert.equal((await state(bob)).profile, null);
  await request(bob, "logout", 204);
  await bobDevice.cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId: bobDevice.id });

  await alice.goto(`${origin}/account`);
  const remainingLogin = await request(otherSession, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  await request(otherSession, "login/finish", 204, { data: await credential(alice, remainingLogin) });
  assert.equal((await state(otherSession)).profile.nickname, "BrowserAlice2");
  const pending = await request(alice, "login/begin", 200, { data: { nickname: "BrowserAlice2" } });
  const aliceId = sql("SELECT id FROM shop_accounts WHERE nickname='BrowserAlice2'").split("\n").at(-1);
  await alice.getByLabel("I want to permanently delete this account.").check();
  await alice.getByRole("button", { name: "Delete account", exact: true }).click();
  await alice.getByText("Account deleted.").waitFor();
  assert.equal(await alice.getByRole("checkbox", { name: /I accept the Terms/ }).isChecked(), false);
  assert.equal((await state(alice)).profile, null);
  const afterDeletion = await credential(alice, pending);
  await request(alice, "login/finish", 401, { data: afterDeletion });
  await request(alice, "login/begin", 401, { data: { nickname: "BrowserAlice2" } });
  assert.match(aliceId, /^[A-Za-z0-9_-]{86}$/);
  for (const table of ["shop_sessions", "shop_passkeys", "shop_challenges", "shop_agreements"]) {
    assert.match(sql(`SELECT count(*) FROM ${table} WHERE account_id='${aliceId}'`), /\b0$/);
  }
  assert.match(sql(`SELECT count(*) FROM shop_accounts WHERE id='${aliceId}'`), /\b0$/);
  assert.equal((await state(otherSession)).profile, null);
  await request(alice, "register/begin", 200, { data: { nickname: "BrowserAlice2", accepted: true, agreement } });

  await checkRecovery(browser);
  assert.equal((await alice.request.get(`${origin}/api/themes`)).status(), 200);
  const legacy = compose(["exec", "-T", "web", "sh", "-c",
    "wget -S -O /dev/null --post-data='{}' http://backend:8080/themes 2>&1 || true"]);
  assert.match(legacy, /HTTP\/1\.1 403/);
  const submitter = await browser.newPage({ viewport: { width: 320, height: 800 } });
  const staffPage = await browser.newPage();
  for (const [page, name] of [[submitter, "ThemeSubmitter"], [staffPage, "ThemeModerator"]]) {
    await client(page);
    await page.goto(`${origin}/account`);
    await fillAndSign(page, name, "Create account");
    await page.getByText("Signed in as").waitFor();
  }
  sql("UPDATE shop_accounts SET role='admin' WHERE nickname='ThemeModerator'");
  await staffPage.getByRole("button", { name: "Sign out", exact: true }).click();
  await staffPage.getByRole("button", { name: "Sign in", exact: true }).waitFor();
  await staffPage.goto(`${origin}/admin`);
  await staffPage.evaluate(() => {
    const getCredential = navigator.credentials.get.bind(navigator.credentials);
    navigator.credentials.get = (options) => {
      window.requestedPasskeyHints = options.publicKey?.hints;
      return getCredential(options);
    };
  });
  await fillAndSign(staffPage, "ThemeModerator", "Use your phone");
  await staffPage.waitForFunction(() => window.requestedPasskeyHints?.includes("hybrid"));
  await staffPage.getByRole("heading", { name: "Shop moderation" }).waitFor();
  const fixture = fileURLToPath(new URL("../../../contracts/theme/fixtures/valid/no-rules.json", import.meta.url));
  await submitter.getByLabel("Theme JSON", { exact: true }).setInputFiles({
    name: "bom.json", mimeType: "application/json",
    buffer: Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), readFileSync(fixture)]),
  });
  await submitter.getByRole("button", { name: "Submit for review" }).click();
  await submitter.getByRole("alert").filter({ hasText: "Invalid theme:" }).waitFor();
  await submitter.getByLabel("Theme JSON", { exact: true }).setInputFiles(fixture);
  await submitter.getByRole("button", { name: "Submit for review" }).click();
  await submitter.getByLabel("Replacement theme JSON").waitFor();
  assert.ok(await submitter.evaluate(() => document.documentElement.scrollWidth <= innerWidth));

  await staffPage.reload();
  const review = staffPage.locator("form").filter({ has: staffPage.getByRole("button", { name: "Approve", exact: true }) });
  await staffPage.getByRole("button", { name: "Confirm passkey", exact: true }).click();
  await staffPage.getByText("Saved.", { exact: true }).waitFor();
  await review.getByLabel("Reason").fill("Browser moderation check");
  await review.getByRole("button", { name: "Approve", exact: true }).click();
  await staffPage.getByRole("button", { name: "Unpublish", exact: true }).waitFor();

  await submitter.reload();
  await submitter.getByRole("link", { name: "View published theme" }).click();
  const themeURL = submitter.url();
  await submitter.getByRole("button", { name: "Like", pressed: false }).click();
  await submitter.getByRole("button", { name: "Like", pressed: true }).waitFor();
  await submitter.getByRole("button", { name: "Save theme", pressed: false }).click();
  await submitter.getByRole("button", { name: "Save theme", pressed: true }).waitFor();
  await submitter.reload();
  await submitter.getByRole("button", { name: "Like", pressed: true }).waitFor();
  await submitter.getByRole("button", { name: "Save theme", pressed: true }).waitFor();
  const visitor = await browser.newPage();
  await visitor.goto(themeURL);
  await visitor.getByText("1 like", { exact: true }).waitFor();
  await visitor.getByRole("link", { name: "Sign in to like or save this theme" }).waitFor();
  await submitter.goto(`${origin}/account`);
  const saved = submitter.locator("section").filter({ has: submitter.getByRole("heading", { name: "Saved themes" }) });
  await saved.getByRole("link").click();
  await submitter.getByRole("textbox", { name: "Comment", exact: true }).fill("<b>plain text</b>");
  await submitter.getByRole("button", { name: "Post comment" }).click();
  await submitter.getByText("Awaiting review", { exact: false }).waitFor();
  await staffPage.reload();
  const commentReview = staffPage.locator("form").filter({ has: staffPage.getByRole("button", { name: "Approve comment" }) });
  await commentReview.getByLabel("Reason").fill("Reviewed plain text");
  const [approval] = await Promise.all([
    staffPage.waitForResponse((response) =>
      new URL(response.url()).pathname.startsWith("/api/account/moderation/comments/") &&
      response.request().method() === "POST"),
    commentReview.getByRole("button", { name: "Approve comment" }).click(),
  ]);
  assert.equal(approval.status(), 204);
  await visitor.reload();
  await visitor.getByText("<b>plain text</b>", { exact: true }).waitFor();
  assert.equal(await visitor.locator(".comment-body b").count(), 0);
  await submitter.getByRole("button", { name: "Report this theme" }).click();
  await submitter.getByLabel("Reason").fill("Browser theme report");
  await submitter.getByRole("button", { name: "Send report" }).click();
  await submitter.getByText("Saved.", { exact: true }).waitFor();

  await staffPage.reload();
  const report = staffPage.locator("form").filter({ has: staffPage.getByRole("button", { name: "Unpublish reported theme" }) });
  await report.getByLabel("Reason").fill("Removing reported theme");
  await report.getByRole("button", { name: "Unpublish reported theme" }).click();
  await staffPage.getByText("Saved.", { exact: true }).waitFor();
  await submitter.reload();
  await submitter.getByRole("heading", { name: "Theme unavailable" }).waitFor();

  await submitter.goto(`${origin}/account`);
  let appeal = submitter.locator("form").filter({ has: submitter.getByRole("button", { name: "Request review" }) });
  await appeal.getByLabel("Reason").fill("Please reconsider");
  await appeal.getByRole("button", { name: "Request review" }).click();
  await submitter.getByText("Review requested.").waitFor();
  await staffPage.reload();
  appeal = staffPage.locator("form").filter({ has: staffPage.getByRole("button", { name: "Record review decision" }) });
  await appeal.getByLabel("Reason").fill("Removal upheld");
  await appeal.getByRole("button", { name: "Record review decision" }).click();
  await staffPage.getByText("Saved.", { exact: true }).waitFor();
  await submitter.reload();
  await submitter.getByText("Review decision: Removal upheld").waitFor();

  console.log("Virtual passkey registration, authentication, settings and rejection checks passed.");
} finally {
  await browser.close();
}
async function checkRecovery(browser) {
  const sink = process.env.SHOP_MAIL_URL;
  assert.match(sink ?? "", /^http:\/\/127\.0\.0\.1:\d+$/);
  async function mail(address, purpose, previous = []) {
    const subject = purpose === "verify" ? "Verify your Moodle Theme Shop recovery email" : "Recover your Moodle Theme Shop account";
    for (let attempt = 0; attempt < 30; attempt++) {
      const list = await fetch(`${sink}/api/v1/messages`, { signal: AbortSignal.timeout(2000) });
      assert.equal(list.status, 200);
      const { messages } = await list.json();
      const item = messages.find(message => message.Subject === subject &&
        message.To.some(to => to.Address === address) && !previous.includes(message.ID));
      if (item) {
        const response = await fetch(`${sink}/api/v1/message/${item.ID}`, { signal: AbortSignal.timeout(2000) });
        const message = await response.json();
        const prefix = `${origin}/account#${purpose}=`;
        const url = message.Text.split(/\r?\n/).find(line => line.startsWith(prefix));
        const proof = url?.slice(prefix.length);
        assert.ok(proof && /^[A-Za-z0-9_-]{43}$/.test(proof), "mail contains a link for the configured origin");
        return { id: item.ID, proof, url };
      }
      await setTimeout(200);
    }
    throw new Error("Expected transactional email did not reach Mailpit.");
  }

  const account = "RecoveryAlice";
  const otherAccount = "RecoveryBob";
  const owner = await browser.newPage({ viewport: { width: 320, height: 800 } });
  const adversary = await browser.newPage();
  const replacement = await browser.newPage();
  const emailReplacement = await browser.newPage();
  for (const page of [owner, adversary, replacement, emailReplacement]) {
    page.setDefaultTimeout(10_000);
    await client(page);
    await page.goto(`${origin}/account`);
  }
  const attempt = (page, proof, status, { nickname = account, method = "code" } = {}) =>
    request(page, "recover/begin", status, { data: { nickname, method, proof } });
  const ownerRow = `account_id=(SELECT id FROM shop_accounts WHERE nickname='${account}')`;

  await fillAndSign(owner, account, "Create account");
  await owner.getByText("Signed in as").waitFor();
  await fillAndSign(adversary, otherAccount, "Create account");
  await adversary.getByText("Signed in as").waitFor();
  const original = (await state(owner)).profile;
  assert.equal(original.recoveryEmail, "");
  await owner.getByRole("button", { name: "Generate offline recovery codes" }).click();
  const list = owner.getByRole("list", { name: "New offline recovery codes" });
  await list.waitFor();
  const codes = await list.getByRole("listitem").allTextContents();
  assert.equal(codes.length, 10);
  assert.equal(new Set(codes).size, 10);
  assert.ok(codes.every(code => /^[A-Za-z0-9_-]{32}$/.test(code)));
  assert.match(sql(`SELECT count(*) FROM shop_recovery_codes WHERE ${ownerRow} AND length(token_hash)=32`), /\b10$/);
  assert.ok(await owner.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await owner.reload();
  await owner.getByText("10 unused offline codes").waitFor();
  assert.equal(await list.count(), 0);

  await attempt(adversary, codes[0], 401, { nickname: otherAccount });
  await attempt(adversary, codes[0], 401, { nickname: "RecoveryMissing" });
  sql(`UPDATE shop_accounts SET status='banned' WHERE nickname='${account}'`);
  await attempt(replacement, codes[0], 401);
  sql(`UPDATE shop_accounts SET status='active',role='moderator' WHERE nickname='${account}'`);
  const rawBegin = (page) => page.request.post(`${origin}/api/account/recover/begin`, {
    headers: { Origin: origin }, data: { nickname: account, method: "code", proof: codes[0] }, timeout: 10_000,
  });
  const racers = [replacement, emailReplacement];
  const starts = await Promise.all(racers.map(rawBegin));
  const winner = starts.findIndex(response => response.status() === 200);
  assert.ok(winner >= 0);
  assert.ok([401, 409].includes(starts[1 - winner].status()));
  const winningPage = racers[winner];
  const enrollment = await credential(winningPage, await starts[winner].json(), true);
  await request(adversary, "recover/finish", 401, { data: enrollment });
  // An existing ban is also enforced after a challenge has been issued.
  sql(`UPDATE shop_accounts SET status='banned' WHERE nickname='${account}'`);
  await request(winningPage, "recover/finish", 401, { data: enrollment });
  sql(`UPDATE shop_accounts SET status='active' WHERE nickname='${account}'`);
  const finished = await Promise.all([0, 1].map(() => winningPage.request.post(`${origin}/api/account/recover/finish`, {
    headers: { Origin: origin }, data: enrollment, timeout: 10_000,
  })));
  const statuses = finished.map(response => response.status());
  assert.equal(statuses.filter(status => status === 204).length, 1);
  assert.ok(statuses.some(status => [401, 409].includes(status)));
  await request(winningPage, "recover/finish", 401, { data: enrollment });
  const offline = (await state(winningPage)).profile;
  assert.equal(offline.nickname, account);
  assert.equal(offline.role, "moderator");
  assert.equal(offline.passkeys.length, 1);
  assert.notEqual(offline.passkeys[0].id, original.passkeys[0].id);
  assert.equal(offline.sessions.length, 1);
  assert.equal(offline.recoveryCodes, 0);
  assert.equal((await state(owner)).profile, null);
  await attempt(adversary, codes[1], 401);
  assert.deepEqual((await state(adversary)).profile.nickname, otherAccount);

  const firstAddress = "recovery-first@example.test";
  const secondAddress = "recovery-second@example.test";
  async function startVerification(address) {
    await request(winningPage, "recovery-email", 204, { method: "PUT", data: { email: address } });
    return mail(address, "verify");
  }

  const staleVerification = await startVerification(firstAddress);
  sql(`UPDATE shop_recovery_tokens SET expires_at=now()-INTERVAL '1 second' WHERE ${ownerRow} AND purpose='verify'`);
  await request(winningPage, "recovery-email/verify", 401, { data: { proof: staleVerification.proof } });
  await request(winningPage, "recovery-email", 204, { method: "PUT", data: { email: firstAddress } });
  const initial = await mail(firstAddress, "verify", [staleVerification.id]);
  assert.equal((await state(winningPage)).profile.recoveryEmail, "");
  await request(adversary, "recovery-email/verify", 401, { data: { proof: initial.proof } });
  const scanner = await browser.newPage();
  assert.equal((await scanner.goto(initial.url)).status(), 200);
  await scanner.getByText(/Sign in to the account that requested/).waitFor();
  assert.match(sql(`SELECT count(*) FROM shop_recovery_tokens WHERE ${ownerRow} AND purpose='verify'`), /\b1$/);
  await winningPage.goto(initial.url);
  await winningPage.getByRole("button", { name: "Verify recovery email" }).click();
  await winningPage.getByText("Recovery email verified.").waitFor();
  assert.equal((await state(winningPage)).profile.recoveryEmail, firstAddress);
  await request(winningPage, "recovery-email/verify", 401, { data: { proof: initial.proof } });

  const change = await startVerification(secondAddress);
  assert.equal((await state(winningPage)).profile.recoveryEmail, firstAddress);
  const verifications = await Promise.all([0, 1].map(() => winningPage.request.post(
    `${origin}/api/account/recovery-email/verify`, {
      headers: { Origin: origin }, data: { proof: change.proof }, timeout: 10_000,
    },
  )));
  const verificationStatuses = verifications.map(response => response.status());
  assert.equal(verificationStatuses.filter(status => status === 204).length, 1);
  assert.ok(verificationStatuses.some(status => [401, 409].includes(status)));
  // An old replica can still write an unverified legacy address during rollout.
  sql(`UPDATE shop_accounts SET recovery_email='legacy-write@example.test' WHERE nickname='${account}'`);
  assert.equal((await state(winningPage)).profile.recoveryEmail, secondAddress);
  await request(scanner, "recover/email", 204, { data: { nickname: "RecoveryMissing" } });
  await request(scanner, "recover/email", 204, { data: { nickname: otherAccount } });
  await request(scanner, "recover/email", 204, { data: { nickname: account } });
  // Cookie-less finish requests have no enrollment and cannot debit a
  // shared finish bucket or affect an unrelated recovery.
  await request(scanner, "recover/finish", 401, { data: {} });
  assert.match(sql("SELECT count(*) FROM shop_recovery_limits WHERE scope='finish'"), /\b0$/);
  const expired = await mail(secondAddress, "email");
  sql(`UPDATE shop_recovery_tokens SET expires_at=now()-INTERVAL '1 second' WHERE ${ownerRow} AND purpose='email'`);
  await attempt(scanner, expired.proof, 401, { method: "email" });
  await request(scanner, "recover/email", 204, { data: { nickname: account } });
  const recovery = await mail(secondAddress, "email", [expired.id]);
  assert.equal((await scanner.request.get(recovery.url, { headers: { Accept: "text/html" } })).status(), 200);
  await scanner.goto(recovery.url);
  await scanner.getByText("Recover your account", { exact: true }).waitFor();
  await attempt(adversary, recovery.proof, 401, { nickname: otherAccount, method: "email" });
  const fresh = racers[1 - winner];
  await fresh.goto(recovery.url);
  await fresh.getByLabel("Nickname", { exact: true }).fill(account);
  await fresh.getByRole("button", { name: "Create replacement passkey" }).click();
  await fresh.getByText(/Account recovered/).waitFor();
  assert.equal((await state(winningPage)).profile, null);
  assert.equal((await state(fresh)).profile.recoveryEmail, secondAddress);
  await attempt(scanner, recovery.proof, 401, { method: "email" });
  await request(scanner, "recover/email", 204, { data: { nickname: account } });
  const removed = await mail(secondAddress, "email", [expired.id, recovery.id]);
  await fresh.getByRole("button", { name: "Remove recovery email" }).click();
  await fresh.getByText(/Recovery email removed/).waitFor();
  assert.equal((await state(fresh)).profile.recoveryEmail, "");
  assert.match(sql(`SELECT count(*) FROM shop_accounts WHERE nickname='${account}'
    AND recovery_email IS NULL AND verified_recovery_email IS NULL`), /\b1$/);
  await attempt(scanner, removed.proof, 401, { method: "email" });
  for (let attempt = 0; attempt < 3; attempt++) {
    await request(scanner, "recover/email", 204, { data: { nickname: "RecoveryLimit" } });
  }
  const limited = await scanner.request.post(`${origin}/api/account/recover/email`, {
    headers: { Origin: origin, "X-Forwarded-For": "192.0.2.42" }, data: { nickname: "RecoveryLimit" }, timeout: 10_000,
  });
  assert.equal(limited.status(), 429);
  assert.ok(Number(limited.headers()["retry-after"]) > 0);
  // Requests already rejected for one nickname must not deplete the
  // shared ingress's allowance for a different nickname.
  for (let attempt = 0; attempt < 20; attempt++) {
    await request(scanner, "recover/email", 429, { data: { nickname: "RecoveryLimit" } });
  }
  await request(scanner, "recover/email", 204, { data: { nickname: "RecoveryUnrelated" } });
  const firstSet = await request(adversary, "recovery-codes", 200);
  const secondSet = await request(adversary, "recovery-codes", 200);
  await attempt(scanner, firstSet.codes[0], 401, { nickname: otherAccount });
  // Model a nearly exhausted generation without spending the attempt budget.
  sql(`DELETE FROM shop_recovery_codes WHERE account_id=(SELECT id FROM shop_accounts WHERE nickname='${otherAccount}')
    AND token_hash != decode(sha256('${secondSet.codes[0]}'), 'hex')`);
  const revokedEnrollment = await attempt(scanner, secondSet.codes[0], 200, { nickname: otherAccount });
  await client(scanner);
  const pendingRevocation = await credential(scanner, revokedEnrollment, true);
  await adversary.reload();
  await adversary.getByText("0 unused offline codes").waitFor();
  await adversary.getByRole("button", { name: "Revoke offline recovery codes" }).click();
  await adversary.getByText("Offline recovery codes revoked.").waitFor();
  await request(scanner, "recover/finish", 401, { data: pendingRevocation });
  sql(`UPDATE shop_sessions SET verified_at=now()-INTERVAL '6 minutes'
    WHERE account_id=(SELECT id FROM shop_accounts WHERE nickname='${otherAccount}')`);
  await request(adversary, "recovery-codes", 403);
  await request(adversary, "recovery-codes", 403, { method: "DELETE" });
  console.log("Virtual passkey recovery, Mailpit, expiry, races, bans, cross-account isolation and revocation passed.");
}
