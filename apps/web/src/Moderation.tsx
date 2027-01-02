import { useCallback, useState } from "react";
import type { FormEvent, ReactNode } from "react";
import { useRequest } from "./useRequest";
import { accountRequest } from "./account-request";

type Submission = {
  id: string;
  revision: string;
  state: string;
  publicId: string;
  reason: string;
  canApprove: boolean;
  canAppeal: boolean;
  appealStatus: string;
  appealResolution: string;
  candidate: { name: string };
};
type Appeal = { id: string; submissionId: string; reason: string; decisionReason: string; evidence: unknown };
type Report = { id: string; themeId: string; reason: string; current: boolean; evidence: unknown };

type Run = (task: () => Promise<unknown>) => Promise<void>;

export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [version, setVersion] = useState(0);
  const run: Run = async (task) => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await task();
      setVersion((value) => value + 1);
      setNotice("Saved.");
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : "The request failed.");
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, notice, version, run };
}

export function ActionStatus({ error, notice, busy }: ReturnType<typeof useAction>) {
  return <>{error && <p role="alert">{error}</p>}{(busy || notice) && <p role="status">{busy ? "Working…" : notice}</p>}</>;
}

export function PagedList<T extends { id: string }>({ path, version, children }: {
  path: string; version: number; children: (item: T) => ReactNode;
}) {
  const [after, setAfter] = useState("");
  const [attempt, setAttempt] = useState(0);
  const load = useCallback(async (signal: AbortSignal) =>
    accountRequest<T[]>(`${path}?after=${encodeURIComponent(after)}`, "GET", undefined, signal),
    [path, after, attempt, version]);
  const state = useRequest(load, true);
  return <>
    {state.status === "loading" && <p role="status">Loading…</p>}
    {state.status === "error" && <p role="alert">{state.message} <button type="button" onClick={() => setAttempt((value) => value + 1)}>Retry</button></p>}
    {state.status === "success" && state.data.length === 0 && <p>No items on this page.</p>}
    {state.data?.map((item) => <section key={item.id}>{children(item)}</section>)}
    {after && <button type="button" onClick={() => setAfter("")}>First page</button>}
    {state.status === "success" && state.data.length === 10 && <button type="button"
      onClick={() => setAfter(state.data[9].id)}>Next page</button>}
  </>;
}

function ThemeUpload({ id, run, disabled }: { id?: string; run: Run; disabled: boolean }) {
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const file = new FormData(form).get("theme");
    void run(async () => {
      if (!(file instanceof File) || !file.size || file.size > 256 * 1024) {
        throw new Error("Choose a theme JSON file of up to 256 KiB.");
      }
      await accountRequest(id ? `submissions/${id}` : "submissions", id ? "PUT" : "POST", file);
      form.reset();
    });
  }
  return <form onSubmit={submit}>
    <label>{id ? "Replacement theme JSON" : "Theme JSON"} <input name="theme" type="file" accept=".json,application/json" required /></label>
    <p>By submitting, you confirm that you have permission to share this theme and allow others to use, modify and share it free of charge. <a href="/terms">Terms of Use</a></p>
    <button disabled={disabled}>{id ? "Submit revision" : "Submit for review"}</button>
  </form>;
}

export function Submissions({ canSubmit }: { canSubmit: boolean }) {
  const action = useAction();
  return <section>
    <h2>Theme submissions</h2>
    <p>Changes to a published theme go back through review. The previous approved revision stays public until a replacement is approved or a moderator unpublishes it.</p>
    {canSubmit ? <ThemeUpload run={action.run} disabled={action.busy} /> : <p>Accept the current agreements to submit a theme.</p>}
    <ActionStatus {...action} />
    <PagedList<Submission> path="submissions" version={action.version}>{(item) => <>
      <h3>{item.candidate.name}</h3>
      <p>{item.state}{item.reason && ` · ${item.reason}`}</p>
      {item.publicId && <a href={`/themes/${item.publicId}`}>View published theme</a>}
      {canSubmit && item.appealStatus !== "open" && <ThemeUpload id={item.id} run={action.run} disabled={action.busy} />}
      {item.appealStatus === "open" && <p>Review requested.</p>}
      {item.appealStatus === "resolved" && <p>Review decision: {item.appealResolution}</p>}
      {item.canAppeal && <form onSubmit={(event) => {
        event.preventDefault();
        const reason = new FormData(event.currentTarget).get("reason");
        void action.run(() => accountRequest(`submissions/${item.id}/appeal`, "POST", { reason, revision: item.revision }));
      }}>
        <Reason /><button disabled={action.busy}>Request review</button>
      </form>}
    </>}</PagedList>
  </section>;
}

export function Reason() {
  return <label>Reason <textarea name="reason" maxLength={1000} required /></label>;
}

export function Moderation({ admin, verify }: { admin: boolean; verify: () => Promise<void> }) {
  const action = useAction();

  function send(event: FormEvent<HTMLFormElement>, path: string, values: object = {}) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    void action.run(() => accountRequest(path, "POST", { ...values, reason: data.get("reason") }));
  }

  return <section>
    <h2>Moderation dashboard</h2>
    <p>Confirm your identity with a passkey before making moderation changes.</p>
    <button type="button" disabled={action.busy} onClick={() => void action.run(verify)}>Confirm passkey</button>
    <ActionStatus {...action} />
    <h3>Submission review</h3>
    <PagedList<Submission> path="moderation/submissions" version={action.version}>{(item) => <>
      <h4>{item.candidate.name}</h4>
      <p>Submission {item.id}</p>
      <p>{item.state}{item.reason && ` · ${item.reason}`}</p>
      <details><summary>Inspect submitted JSON</summary><pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{JSON.stringify(item.candidate, null, 2)}</pre></details>
      {(item.state === "pending" || item.publicId) && <form onSubmit={(event) => {
        const submitter = (event.nativeEvent as SubmitEvent).submitter as HTMLButtonElement | null;
        send(event, `moderation/submissions/${item.id}`, { action: submitter?.value, revision: item.revision });
      }}>
        <Reason />
        {item.canApprove && <button value="approve" disabled={action.busy}>Approve</button>}
        {item.state === "pending" && <button value="reject" disabled={action.busy}>Reject</button>}
        {item.publicId && <button value="unpublish" disabled={action.busy}>Unpublish</button>}
      </form>}
    </>}</PagedList>
    <h3>Open reports</h3>
    <PagedList<Report> path="moderation/reports" version={action.version}>{(item) => <>
      {item.themeId ? <a href={`/themes/${item.themeId}`}>Reported theme {item.themeId}</a> : <p>Theme removed</p>}
      <p>{item.reason}</p>
      <details><summary>Inspect reported revision</summary><pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{JSON.stringify(item.evidence, null, 2)}</pre></details>
      <form onSubmit={(event) => {
        const submitter = (event.nativeEvent as SubmitEvent).submitter as HTMLButtonElement | null;
        send(event, `moderation/reports/${item.id}`, { action: submitter?.value });
      }}>
        <Reason /><button value="resolve" disabled={action.busy}>Resolve report</button>
        {item.themeId && !item.current && <p>This report refers to an earlier revision.</p>}
        {item.current && <button value="unpublish" disabled={action.busy}>Unpublish reported theme</button>}
      </form>
    </>}</PagedList>
    <h3>Review requests</h3>
    <PagedList<Appeal> path="moderation/appeals" version={action.version}>{(item) => <>
      <p>Submission {item.submissionId}</p>
      <p>Review request: {item.reason}</p>
      <p>Original decision: {item.decisionReason}</p>
      <details><summary>Inspect the content under review</summary><pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{JSON.stringify(item.evidence, null, 2)}</pre></details>
      <form onSubmit={(event) => send(event, `moderation/appeals/${item.id}`)}>
        <Reason /><button disabled={action.busy}>Record review decision</button>
      </form>
    </>}</PagedList>
    <h3>Account moderation</h3>
    <form onSubmit={(event) => {
      const data = new FormData(event.currentTarget);
      send(event, `moderation/accounts/${encodeURIComponent(String(data.get("nickname")))}`, {
        action: data.get("action"), role: data.get("role"), hours: Number(data.get("hours")),
      });
    }}>
      <label>Nickname <input name="nickname" pattern="[A-Za-z0-9_]{3,24}" required /></label>
      <label>Action <select name="action"><option value="ban">Ban</option><option value="unban">Unban</option>{admin && <option value="role">Change role</option>}</select></label>
      <label>Ban duration in hours (0 for indefinite) <input name="hours" type="number" min="0" max="8760" defaultValue="0" required /></label>
      {admin && <label>New role <select name="role"><option>member</option><option>moderator</option><option>admin</option></select></label>}
      <Reason /><button disabled={action.busy}>Apply account action</button>
    </form>

  </section>;
}

export function ThemeReport({ id, revision }: { id: string; revision: string }) {
  const [open, setOpen] = useState(false);
  return open ? <ThemeReportForm id={id} revision={revision} /> : <button type="button" onClick={() => setOpen(true)}>Report this theme</button>;
}

function ThemeReportForm({ id, revision }: { id: string; revision: string }) {
  const action = useAction();
  const load = useCallback((signal: AbortSignal) => accountRequest<{ submissions: boolean; profile: unknown }>("state", "GET", undefined, signal), []);
  const state = useRequest(load);
  if (state.status === "loading") return <p role="status">Loading report options…</p>;
  if (state.status === "error") return <p role="alert">{state.message}</p>;
  if (!state.data.submissions) return <p>Online reports are unavailable. See the <a href="/content-rules">content rules</a> for reporting options.</p>;
  return <section>
    <h2>Report this theme</h2>
    {state.data.profile ? <form onSubmit={(event) => {
      event.preventDefault();
      const form = event.currentTarget;
      const reason = new FormData(form).get("reason");
      void action.run(async () => {
        await accountRequest(`themes/${encodeURIComponent(id)}/report`, "POST", { reason, revision });
        form.reset();
      });
    }}><Reason /><button disabled={action.busy}>Send report</button></form> : <a href="/account">Sign in to report</a>}
    <ActionStatus {...action} />
  </section>;
}

export function NetworkRestrictions({ verify }: { verify: () => Promise<void> }) {
  const action = useAction();
  return <section>
    <h2>Temporary network restrictions</h2>
    <p>Restricts writes from an address, which may be shared by multiple people. Browsing remains available.</p>
    <button type="button" disabled={action.busy} onClick={() => void action.run(verify)}>Confirm passkey for network changes</button>
    <ActionStatus {...action} />
    <form onSubmit={(event) => {
      event.preventDefault();
      const data = new FormData(event.currentTarget);
      void action.run(() => accountRequest("moderation/network-restrictions", "PUT", {
        address: data.get("address"), hours: Number(data.get("hours")),
      }));
    }}>
      <label>IP address <input name="address" required /></label>
      <label>Hours (0 to remove) <input name="hours" type="number" min="0" max="48" defaultValue="1" required /></label>
      <button disabled={action.busy}>Apply network restriction</button>
    </form>
  </section>;
}
