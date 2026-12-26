import { useCallback, useState } from "react";
import { AccountRequestError, accountRequest } from "./account-request";
import type { ThemePage } from "./api";
import { useRequest } from "./useRequest";

type Engagement = { likes: number; liked: boolean; saved: boolean; signedIn: boolean };

export function ThemeEngagement({ id }: { id: string }) {
  const [attempt, setAttempt] = useState(0);
  const [current, setCurrent] = useState<Engagement>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const endpoint = `themes/${encodeURIComponent(id)}`;
  const load = useCallback(async (signal: AbortSignal) => {
    try {
      return await accountRequest<Engagement>(`${endpoint}/engagement`, "GET", undefined, signal);
    } catch (problem) {
      // Read-only deployments may have no account/community routes.
      if (problem instanceof AccountRequestError && problem.status === 404) return null;
      throw problem;
    }
  }, [endpoint, attempt]);
  const state = useRequest(load, true);
  const data = current ?? state.data;

  async function change(action: "like" | "save", active: boolean) {
    setBusy(true);
    setError("");
    try {
      setCurrent(await accountRequest<Engagement>(`${endpoint}/${action}`, active ? "DELETE" : "PUT"));
    } catch (problem) {
      if (problem instanceof AccountRequestError && problem.status === 401) {
        setCurrent(undefined);
        setAttempt((value) => value + 1);
      }
      setError(problem instanceof Error ? problem.message : "Could not update this theme.");
    } finally {
      setBusy(false);
    }
  }

  if (state.status === "success" && data === null) return null;
  return <section aria-label="Theme likes and saves">
    {state.status === "loading" && !data && <p role="status">Loading likes…</p>}
    {state.status === "error" && <p role="alert">{state.message} <button type="button" onClick={() => setAttempt((value) => value + 1)}>Retry</button></p>}
    {data && <>
      <p role="status">{data.likes} {data.likes === 1 ? "like" : "likes"}</p>
      {data.signedIn ? <>
        <button type="button" aria-pressed={data.liked} disabled={busy} onClick={() => void change("like", data.liked)}>Like</button>
        <button type="button" aria-pressed={data.saved} disabled={busy} onClick={() => void change("save", data.saved)}>Save theme</button>
      </> : <a href="/account">Sign in to like or save this theme</a>}
    </>}
    {error && <p role="alert">{error}</p>}
  </section>;
}

export function SavedThemes() {
  const [after, setAfter] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [removing, setRemoving] = useState("");
  const [error, setError] = useState("");
  const load = useCallback((signal: AbortSignal) =>
    accountRequest<ThemePage>(`saved-themes?after=${encodeURIComponent(after)}`, "GET", undefined, signal),
    [after, attempt]);
  const state = useRequest(load);

  async function unsave(id: string) {
    setRemoving(id);
    setError("");
    try {
      await accountRequest(`themes/${encodeURIComponent(id)}/save`, "DELETE");
      setAttempt((value) => value + 1);
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : "Could not remove the saved theme.");
    } finally {
      setRemoving("");
    }
  }

  return <section>
    <h2>Saved themes</h2>
    {state.status === "loading" && <p role="status">Loading saved themes…</p>}
    {state.status === "error" && <p role="alert">{state.message} <button type="button" onClick={() => setAttempt((value) => value + 1)}>Retry</button></p>}
    {error && <p role="alert">{error}</p>}
    {state.status === "success" && <>
      {state.data.items.length === 0 && <p>{after ? "No more saved themes." : "These themes are private to your account. Save a theme from its details page."}</p>}
      <ul>{state.data.items.map((theme) => <li key={theme.id}>
        <a href={`/themes/${encodeURIComponent(theme.id)}`}>{theme.name}</a>{" "}
        <button type="button" aria-label={`Remove ${theme.name} from saved themes`} disabled={!!removing} onClick={() => void unsave(theme.id)}>Remove</button>
      </li>)}</ul>
      {state.data.nextCursor && <button type="button" onClick={() => setAfter(state.data.nextCursor ?? "")}>Next page</button>}
    </>}
    {after && <button type="button" onClick={() => setAfter("")}>First page</button>}
  </section>;
}
