import { LegalLinks, legal } from "./Legal";
import { useEffect, useState } from "react";
import type { FormEvent } from "react";

type Passkey = { id: string; created: string };
type Session = { id: string; created: string; expires: string; current: boolean };
type Profile = {
  nickname: string;
  agreementCurrent: boolean;
  recoveryEmail: string;

  passkeys: Passkey[];
  sessions: Session[];
};
type AccountState = {
  enabled: boolean;
  registration: boolean;
  agreement: string;
  profile: Profile | null;
};

async function accountRequest<T>(path: string, method = "GET", data?: object): Promise<T> {
  const response = await fetch(`/api/account/${path}`, {
    method,
    headers: data ? { "Content-Type": "application/json" } : undefined,
    body: data ? JSON.stringify(data) : undefined,
  });
  if (!response.ok) {
    const message = (await response.json().catch(() => null))?.error;
    throw new Error(typeof message === "string" ? message : "Could not reach the account service.");
  }
  return response.status === 204 ? undefined as T : response.json();
}

function canUsePasskeys() {
  const credential = window.PublicKeyCredential;
  return window.isSecureContext && !!credential &&
    typeof credential.parseCreationOptionsFromJSON === "function" &&
    typeof credential.parseRequestOptionsFromJSON === "function" &&
    typeof credential.prototype.toJSON === "function";
}

async function ceremony(action: "register" | "login" | "add" | "verify", nickname?: string, accepted = false) {
  if (!canUsePasskeys()) throw new Error("Open the shop in a secure context with a current passkey-capable browser.");
  const { publicKey } = await accountRequest<{ publicKey: unknown }>(
    `${action}/begin`, "POST", nickname === undefined ? undefined : { nickname, ...(action === "register" ? { agreement: legal.version, accepted } : {}) },
  );
  let credential: Credential | null;
  try {
    credential = action === "register" || action === "add"
      ? await navigator.credentials.create({
          publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(publicKey as PublicKeyCredentialCreationOptionsJSON),
        })
      : await navigator.credentials.get({
          publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(publicKey as PublicKeyCredentialRequestOptionsJSON),
        });
  } catch (error) {
    if (error instanceof DOMException && error.name === "NotAllowedError") {
      throw new Error("The passkey request was cancelled, expired, or could not find a matching passkey.");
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

export function Account() {
  const [state, setState] = useState<AccountState>();
  const [accepted, setAccepted] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [error, setError] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);

  useEffect(() => {
    document.title = "Account · Moodle Theme Shop";
    let active = true;
    accountRequest<AccountState>("state")
      .then((data) => { if (active) setState(data); })
      .catch(() => { if (active) setError("Could not load your account. Reload this page to try again."); });
    return () => { active = false; };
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
      if (refreshed) { setState(refreshed); setAccepted(false); }
    } finally {
      setBusy(false);
    }
  }

  function sign(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const nickname = String(new FormData(event.currentTarget).get("nickname"));
    const register = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "register";
    void perform(() => ceremony(register ? "register" : "login", nickname, accepted), register ? "Account created." : "Signed in.");
  }

  function rename(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const nickname = String(new FormData(event.currentTarget).get("nickname"));
    void perform(() => accountRequest("nickname", "PATCH", { nickname }), "Nickname saved.");
  }

  function saveEmail(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const email = String(new FormData(event.currentTarget).get("email"));
    void perform(() => accountRequest("recovery-email", "PUT", { email }), "Recovery email setting saved.");
  }

  const profile = state?.profile;
  return (
    <main className="theme-details account-page">
      <a href="/">Back to theme catalog</a>
      <h1>Account</h1>
      <LegalLinks />
      <p role="status">{message || (busy ? "Working…" : !state && !error ? "Loading account…" : "")}</p>
      <p role="alert">{error}</p>
      {state && !state.enabled && <p>Accounts are currently unavailable.</p>}
      {state?.enabled && !profile && (
        <form onSubmit={sign}>
          <fieldset disabled={busy}>
            <legend>Sign in with a passkey</legend>
            <NicknameField />
            <button type="submit" className="download-button">Sign in</button>
            {state.registration && <>
              <LegalLinks />
              <label><input type="checkbox" checked={accepted} onChange={event => setAccepted(event.target.checked)} /> I accept the Terms of Use and Content Rules ({legal.version}).</label>
              <p>Read the Privacy Notice above. Recovery email is optional and can be added separately after registration.</p>
              <button type="submit" value="register" disabled={!accepted || state.agreement !== legal.version}>Create account</button>
            </>}
          </fieldset>
        </form>
      )}
      {profile && (
        <>
          {!profile.agreementCurrent && <section><h2>Updated agreements require your acceptance</h2><LegalLinks />
            <label><input type="checkbox" checked={accepted} onChange={event => setAccepted(event.target.checked)} /> I accept the current Terms of Use and Content Rules.</label>
            <button disabled={busy || !accepted || state?.agreement !== legal.version} onClick={() => void perform(() => accountRequest("agreements", "POST", { agreement: legal.version, accepted }), "Agreements accepted.")}>Accept updated agreements</button>
          </section>}
          <p>Signed in as <strong>{profile.nickname}</strong></p>
          <button type="button" disabled={busy} onClick={() => void perform(
            () => accountRequest("logout", "POST"), "Signed out.",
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
            <form key={profile.recoveryEmail} onSubmit={saveEmail}>
              <fieldset disabled={busy}>
                <legend>Recovery email</legend>
                <label>Email (optional)
                  <input name="email" type="email" autoComplete="email" maxLength={254}
                    defaultValue={profile.recoveryEmail} aria-describedby="recovery-help" />
                </label>
                <p id="recovery-help">The address is stored unverified. Email recovery is unavailable. Leave the field blank and save to remove the address.</p>
                <button type="submit">Save optional recovery email choice</button>
              </fieldset>
            </form>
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
            <p>Deletion removes your nickname, passkeys, recovery email and sessions from the active shop. Curated themes and their author text stay in the catalog and its backups. Deleted database rows may remain in database history until garbage collection.</p>
            <label>
              <input type="checkbox" checked={confirmDelete} disabled={busy}
                onChange={(event) => setConfirmDelete(event.currentTarget.checked)} />
              I want to permanently delete this account.
            </label>
            <button type="button" disabled={busy || !confirmDelete} onClick={() => void perform(
              () => accountRequest("settings", "DELETE"), "Account deleted.",
            )}>Delete account</button>
          </section>
        </>
      )}
    </main>
  );
}
