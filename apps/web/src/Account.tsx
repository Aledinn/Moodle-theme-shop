import { ThemePreference } from "./ThemePreference";
import { CommentModeration } from "./Comments";
import { SavedThemes } from "./Engagement";
import { Moderation, NetworkRestrictions, Submissions } from "./Moderation";
import { accountRequest } from "./account-request";
import { LegalLinks, legal } from "./Legal";
import { useEffect, useRef, useState } from "react";
import type { FormEvent } from "react";

type Passkey = { id: string; created: string };
type Session = { id: string; created: string; expires: string; current: boolean };
type Profile = {
  nickname: string;
  role: "member" | "moderator" | "admin";
  agreementCurrent: boolean;
  recoveryEmail: string;
  recoveryCodes: number;
  passkeys: Passkey[];
  sessions: Session[];
};
type AccountState = {
  enabled: boolean;
  registration: boolean;
  submissions: boolean;
  abuseControls: boolean;
  recoveryEmailAvailable: boolean;
  agreement: string;
  profile: Profile | null;
};

function canUsePasskeys() {
  const credential = window.PublicKeyCredential;
  return window.isSecureContext && !!credential &&
    typeof credential.parseCreationOptionsFromJSON === "function" &&
    typeof credential.parseRequestOptionsFromJSON === "function" &&
    typeof credential.prototype.toJSON === "function";
}

async function ceremony(action: "register" | "login" | "add" | "verify" | "recover", data?: object, preferPhone = false) {
  if (!canUsePasskeys()) throw new Error("Open the shop in a secure context with a current passkey-capable browser.");
  const { publicKey } = await accountRequest<{ publicKey: unknown }>(
    `${action}/begin`, "POST", data,
  );
  let credential: Credential | null;
  try {
    credential = action === "register" || action === "add" || action === "recover"
      ? await navigator.credentials.create({
          publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(publicKey as PublicKeyCredentialCreationOptionsJSON),
        })
      : await navigator.credentials.get({
          publicKey: {
            ...PublicKeyCredential.parseRequestOptionsFromJSON(publicKey as PublicKeyCredentialRequestOptionsJSON),
            ...(preferPhone ? { hints: ["hybrid"] } : {}),
          },
        });
  } catch (error) {
    if (error instanceof DOMException && error.name === "NotAllowedError") {
      throw new Error(preferPhone
        ? "Phone sign-in did not complete. Try again and choose Use another device if the browser shows a list of options."
        : "The passkey request was cancelled, expired, or could not find a matching passkey.");
    }
    if (error instanceof DOMException && error.name === "InvalidStateError") {
      throw new Error("A passkey from this authenticator may already be registered.");
    }
    throw new Error("This browser could not complete the passkey request.");
  }
  if (!(credential instanceof PublicKeyCredential)) throw new Error("The passkey request did not complete.");
  await accountRequest(`${action}/finish`, "POST", credential.toJSON());
}

function dateLabel(value: string) {
  return new Date(value).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function NicknameField({ value = "" }: { value?: string }) {
  return (
    <>
      <label>
        Nickname
        <input name="nickname" autoComplete="username" required minLength={3}
          maxLength={24} pattern="[A-Za-z0-9_]{3,24}" defaultValue={value}
          aria-describedby="nickname-rules" />
      </label>
      <small id="nickname-rules">Use 3–24 letters (A–Z), digits or underscores. Capitalization does not affect uniqueness.</small>
    </>
  );
}

type RecoveryLink = { purpose: "verify" | "email"; proof: string };

export function Account({ adminPage = false }: { adminPage?: boolean }) {
  const [state, setState] = useState<AccountState>();
  const [accepted, setAccepted] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [error, setError] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [codes, setCodes] = useState<string[]>([]);
  const [recovering, setRecovering] = useState(false);
  const [link, setLink] = useState<RecoveryLink>();
  const recoveryHeading = useRef<HTMLLegendElement>(null);

  useEffect(() => {
    if (recovering && state?.enabled) recoveryHeading.current?.focus();
  }, [recovering, state?.enabled]);

  useEffect(() => {
    document.title = "Account · Moodle Theme Shop";
    let active = true;
    function loadAccount() {
      accountRequest<AccountState>("state")
        .then((data) => { if (active) setState(data); })
        .catch(() => { if (active) setError("Could not load your account. Reload this page to try again."); });
    }
    function readRecoveryLink() {
      const fragment = /^(verify|email)=([A-Za-z0-9_-]{43})$/.exec(window.location.hash.slice(1));
      if (!fragment) return;
      setLink({ purpose: fragment[1] === "verify" ? "verify" : "email", proof: fragment[2] });
      setRecovering(fragment[1] === "email");
      history.replaceState(history.state, "", window.location.pathname + window.location.search);
    }
    function onLinkChange() {
      readRecoveryLink();
      loadAccount();
    }
    onLinkChange();
    window.addEventListener("hashchange", onLinkChange);
    return () => {
      active = false;
      window.removeEventListener("hashchange", onLinkChange);
    };
  }, []);

  async function perform(task: () => Promise<unknown>, success: string) {
    setBusy(true);
    setError("");
    setMessage("");
    try {
      await task();
      setState(await accountRequest<AccountState>("state"));
      setMessage(success);
      setAccepted(false);
      setConfirmDelete(false);
    } catch (err) {
      setError(err instanceof Error ? err.message : "The request failed.");
      const refreshed = await accountRequest<AccountState>("state").catch(() => null);
      if (refreshed) { setState(refreshed); setAccepted(false); if (!refreshed.profile) setCodes([]); }
    } finally {
      setBusy(false);
    }
  }

  function sign(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const nickname = String(new FormData(event.currentTarget).get("nickname"));
    const choice = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value");
    const register = choice === "register";
    void perform(() => ceremony(register ? "register" : "login", register ? { nickname, agreement: legal.version, accepted } : { nickname }, choice === "phone"), register ? "Account created." : "Signed in.");
  }

  function rename(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const nickname = String(new FormData(event.currentTarget).get("nickname"));
    void perform(() => accountRequest("nickname", "PATCH", { nickname }), "Nickname saved.");
  }

  function saveEmail(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const email = String(new FormData(event.currentTarget).get("email"));
    event.currentTarget.reset();
    void perform(() => accountRequest("recovery-email", "PUT", { email }), "Verification requested. Check your email and open the verification link.");
  }

  function recover(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const fields = new FormData(form);
    const nickname = String(fields.get("nickname"));
    const sendLink = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "email";
    if (sendLink) {
      void perform(() => accountRequest("recover/email", "POST", { nickname }),
        "If that account has an active recovery address, a link will be sent.");
      return;
    }
    const proof = link?.purpose === "email" ? link.proof : String(fields.get("proof"));
    const method = link?.purpose === "email" ? "email" : "code";
    if (!proof.trim()) {
      setError("Enter an offline recovery code or request a recovery email.");
      setMessage("");
      return;
    }
    void perform(async () => {
      await ceremony("recover", { nickname, proof, method });
      setRecovering(false);
      setLink(undefined);
      setCodes([]);
    }, "Account recovered. The replacement passkey is now active. Generate new offline codes.");
  }

  function clearCodes() {
    setCodes([]);
  }

  function signOut() {
    clearCodes();
    return accountRequest("logout", "POST");
  }

  const profile = state?.profile;
  const staff = profile?.role === "admin" || profile?.role === "moderator";
  const moderation = staff && (
    <>
      {state?.submissions && <>
        <Moderation admin={profile.role === "admin"} verify={() => ceremony("verify")} />
        {state.abuseControls && <CommentModeration />}
      </>}
      {state?.abuseControls && <NetworkRestrictions verify={() => ceremony("verify")} />}
    </>
  );
  return (
    <main className="theme-details account-page">
      <div className="page-navigation"><a href="/">Back to theme catalog</a><ThemePreference /></div>
      <h1>{adminPage ? "Shop moderation" : "Account"}</h1>
      {adminPage && <a href="/account">Manage your account</a>}
      <LegalLinks />
      <p role="status">{message || (busy ? "Working…" : !state && !error ? "Loading account…" : "")}</p>
      <p role="alert">{error}</p>
      {state && !state.enabled && <p>Accounts are currently unavailable.</p>}
      {state?.enabled && recovering && (
        <form onSubmit={recover}>
          <fieldset disabled={busy}>
            <legend ref={recoveryHeading} tabIndex={-1}>Recover your account</legend>
            <p>Recovery replaces your existing passkeys, signs out your sessions and revokes your offline codes.</p>
            <NicknameField />
            {link?.purpose !== "email" && <label>Offline recovery code
              <input name="proof" autoComplete="off" autoCapitalize="none" spellCheck={false} maxLength={64} />
            </label>}
            <button type="submit">Create replacement passkey</button>
            {link?.purpose !== "email" && state.recoveryEmailAvailable &&
              <button type="submit" value="email">Send recovery email</button>}
            <button type="button" onClick={() => { setRecovering(false); setLink(undefined); }}>Cancel recovery</button>
            <p>If you lose every passkey and recovery method, the shop cannot restore access to your account.</p>
          </fieldset>
        </form>
      )}
      {state?.enabled && !profile && link?.purpose === "verify" &&
        <p>Sign in to the account that requested this verification, then confirm the email below.</p>}
      {state?.enabled && !profile && !recovering && (
        <form onSubmit={sign}>
          <fieldset disabled={busy}>
            <legend>Sign in with a passkey</legend>
            <NicknameField />
            <button type="submit" className="download-button">Sign in</button>
            <button type="submit" value="phone" aria-describedby="phone-passkey-help">Use your phone</button>
            <p id="phone-passkey-help">If your passkey is on your phone, choose “Use another device” if prompted, then scan the QR code with your phone.</p>
            {state.registration && !adminPage && <>
              <LegalLinks />
              <label><input type="checkbox" checked={accepted} onChange={event => setAccepted(event.target.checked)} /> I accept the Terms of Use and Content Rules ({legal.version}).</label>
              <p>Read the Privacy Notice above. Recovery email is optional and can be added separately after registration.</p>
              <button type="submit" value="register" disabled={!accepted || state.agreement !== legal.version}>Create account</button>
            </>}
          </fieldset>
        </form>
      )}
      {state?.enabled && !profile && !recovering &&
        <button type="button" disabled={busy} onClick={() => setRecovering(true)}>Recover account</button>}
      {adminPage && profile && !recovering && (
        <>
          {staff ? moderation : <p>A moderator or administrator account is required.</p>}
          <button type="button" disabled={busy} onClick={() => void perform(signOut, "Signed out.")}>Sign out</button>
        </>
      )}
      {!adminPage && profile && !recovering && (
        <>
          {!profile.agreementCurrent && <section><h2>Updated agreements require your acceptance</h2><LegalLinks />
            <label><input type="checkbox" checked={accepted} onChange={event => setAccepted(event.target.checked)} /> I accept the current Terms of Use and Content Rules.</label>
            <button disabled={busy || !accepted || state?.agreement !== legal.version} onClick={() => void perform(() => accountRequest("agreements", "POST", { agreement: legal.version, accepted }), "Agreements accepted.")}>Accept updated agreements</button>
          </section>}
          <p>Signed in as <strong>{profile.nickname}</strong></p>
          <SavedThemes />
          {state?.submissions && <Submissions canSubmit={profile.agreementCurrent} />}
          {staff && <a href="/admin">Open moderation dashboard</a>}
          {moderation}
          <button type="button" disabled={busy} onClick={() => void perform(
            signOut, "Signed out.",
          )}>Sign out</button>
          <section aria-labelledby="account-identity">
            <h2 id="account-identity">Profile</h2>
            <form key={profile.nickname} onSubmit={rename}>
              <fieldset disabled={busy}>
                <legend>Change nickname</legend>
                <NicknameField value={profile.nickname} />
                <button type="submit">Save nickname</button>
              </fieldset>
            </form>
          </section>
          <section aria-labelledby="account-recovery">
            <h2 id="account-recovery">Account recovery</h2>
            <p>Generate offline codes or verify an optional email address. Recovery changes require a recent passkey check.</p>
            <p>{profile.recoveryCodes} unused offline codes</p>
            <button type="button" disabled={busy} onClick={() => void perform(async () => {
              clearCodes();
              const result = await accountRequest<{ codes: string[] }>("recovery-codes", "POST");
              setCodes(result.codes);
            }, "New recovery codes generated.")}>
              {profile.recoveryCodes ? "Replace offline recovery codes" : "Generate offline recovery codes"}
            </button>
            <button type="button" disabled={busy} onClick={() => void perform(async () => {
              await accountRequest("recovery-codes", "DELETE");
              clearCodes();
            }, "Offline recovery codes revoked.")}>Revoke offline recovery codes</button>
            {codes.length > 0 && <div>
              <p>Save these codes somewhere safe offline now. Each works once and is shown only here.</p>
              <ul className="account-recovery-codes" aria-label="New offline recovery codes">{codes.map(code => <li key={code}><code>{code}</code></li>)}</ul>
              <button type="button" onClick={clearCodes}>Hide recovery codes</button>
            </div>}
            <h3>Optional recovery email</h3>
            <p>{profile.recoveryEmail ? <>Verified address <strong>{profile.recoveryEmail}</strong></> : "No verified address."}</p>
            {state?.recoveryEmailAvailable && <form onSubmit={saveEmail}>
              <fieldset disabled={busy}>
                <legend>{profile.recoveryEmail ? "Change recovery email" : "Enable email recovery"}</legend>
                <label>Email address
                  <input name="email" type="email" autoComplete="email" maxLength={254} required />
                </label>
                <button type="submit">Send verification email</button>
              </fieldset>
            </form>}
            {link?.purpose === "verify" && <button type="button" disabled={busy} onClick={() => void perform(async () => {
              await accountRequest("recovery-email/verify", "POST", { proof: link.proof });
              setLink(undefined);
            }, "Recovery email verified.")}>Verify recovery email</button>}
            <button type="button" disabled={busy} onClick={() => void perform(
              () => accountRequest("recovery-email", "PUT", { email: "" }),
              "Recovery email removed and pending links revoked.",
            )}>Remove recovery email</button>
          </section>
          <section aria-labelledby="account-security">
            <h2 id="account-security">Passkeys and security</h2>
            <p>Adding or removing a passkey, changing the recovery email and deleting the account require a passkey check within the last five minutes.</p>
            <button type="button" disabled={busy} onClick={() => void perform(
              () => ceremony("verify"), "Identity confirmed.",
            )}>Confirm identity with passkey</button>
            <button type="button" disabled={busy} onClick={() => void perform(
              () => ceremony("add"), "Passkey added.",
            )}>Add passkey</button>
            <ul>{profile.passkeys.map((key, index) => (
              <li key={key.id}>
                Passkey {index + 1} · Added {dateLabel(key.created)}
                <button type="button" disabled={busy || profile.passkeys.length === 1}
                  aria-label={`Remove passkey ${index + 1}`}
                  onClick={() => void perform(
                    () => accountRequest(`passkeys/${encodeURIComponent(key.id)}`, "DELETE"), "Passkey removed.",
                  )}>Remove</button>
              </li>
            ))}</ul>
            {profile.passkeys.length === 1 && <p>Add another passkey before removing this one.</p>}
          </section>
          <section aria-labelledby="account-sessions">
            <h2 id="account-sessions">Active sessions</h2>
            <ul>{profile.sessions.map((session) => (
              <li key={session.id}>
                {session.current ? "This session" : "Other session"} · Started {dateLabel(session.created)} · Expires {dateLabel(session.expires)}
                {!session.current && <button type="button" disabled={busy}
                  aria-label={`Revoke session started ${dateLabel(session.created)}`}
                  onClick={() => void perform(
                    () => accountRequest(`sessions/${encodeURIComponent(session.id)}`, "DELETE"), "Session revoked.",
                  )}>Revoke</button>}
              </li>
            ))}</ul>
          </section>
          <section aria-labelledby="account-delete">
            <h2 id="account-delete">Delete account</h2>
            <p>Deletion removes your nickname, passkeys, recovery credentials and sessions from the active shop. Curated themes and their author text stay in the catalog and its backups. Deleted database rows may remain in database history until garbage collection.</p>
            <p>Published comments remain visible under “Deleted account” until individually removed or their theme is removed. Staff can retain copies of reported revisions and moderation decisions after account deletion.</p>
            <label>
              <input type="checkbox" checked={confirmDelete} disabled={busy}
                onChange={(event) => setConfirmDelete(event.currentTarget.checked)} />
              I want to permanently delete this account.
            </label>
            <button type="button" disabled={busy || !confirmDelete} onClick={() => void perform(
              async () => { await accountRequest("settings", "DELETE"); clearCodes(); }, "Account deleted.",
            )}>Delete account</button>
          </section>
        </>
      )}
    </main>
  );
}
