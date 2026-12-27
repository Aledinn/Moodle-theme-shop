import { useCallback, useRef, useState } from "react";
import type { FormEvent } from "react";
import { AccountRequestError, accountRequest } from "./account-request";
import { ActionStatus, PagedList, Reason, useAction } from "./Moderation";
import { useRequest } from "./useRequest";

type Comment = {
  id: string;
  revision: string;
  nickname: string;
  body: string;
  state: "visible" | "pending";
  own: boolean;
  created: string;
  edited: string | null;
};
type CommentPage = { items: Comment[]; nextCursor: string | null; signedIn: boolean; canPost: boolean };

function Timestamp({ value }: { value: string }) {
  return <time dateTime={value}>{new Date(value).toLocaleString()}</time>;
}

export function ThemeComments({ id }: { id: string }) {
  const action = useAction();
  const version = action.version;
  const [after, setAfter] = useState("");
  const [retry, setRetry] = useState(0);
  const lastPost = useRef<{ body: string; key: string } | undefined>(undefined);
  const endpoint = `themes/${encodeURIComponent(id)}/comments`;
  const load = useCallback(async (signal: AbortSignal) => {
    try {
      return await accountRequest<CommentPage>(`${endpoint}?after=${encodeURIComponent(after)}`, "GET", undefined, signal);
    } catch (error) {
      if (error instanceof AccountRequestError && error.status === 404) return null;
      throw error;
    }
  }, [after, endpoint, retry, version]);
  const state = useRequest(load, true);
  if (state.status === "success" && !state.data) return null;

  function add(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const body = String(new FormData(form).get("body"));
    if (!lastPost.current || lastPost.current.body !== body) lastPost.current = { body, key: crypto.randomUUID() };
    const requestKey = lastPost.current.key;
    void action.run(async () => {
      await accountRequest(endpoint, "POST", { body, requestKey });
      lastPost.current = undefined;
      form.reset();
    });
  }

  return <section aria-label="Theme comments">
    <h2>Comments</h2>
    {state.status === "loading" && <p role="status">Loading comments…</p>}
    {state.status === "error" && <p role="alert">{state.message} <button type="button" onClick={() => setRetry((value) => value + 1)}>Retry</button></p>}
    {state.data?.canPost ? <form onSubmit={add}>
      <label>Comment <textarea name="body" maxLength={2000} disabled={action.busy} required /></label>
      <button disabled={action.busy}>Post comment</button>
    </form> : state.data && <a href="/account">{state.data.signedIn ? "Accept the current agreements to comment" : "Sign in to comment"}</a>}
    <ActionStatus {...action} />
    {state.data?.items.length === 0 && <p>No comments on this page.</p>}
    {state.data?.items.map((item) => <article key={item.id}>
      <p><strong>{item.nickname}</strong>{" · "}<Timestamp value={item.created} />
        {item.edited && <> · Edited <Timestamp value={item.edited} /></>}
        {item.state === "pending" && <> · Awaiting review</>}
      </p>
      <p className="comment-body">{item.body}</p>
      {item.own ? <details key={item.revision}>
        <summary>Edit or delete comment</summary>
        {state.data?.canPost && <form onSubmit={(event) => {
          event.preventDefault();
          const body = new FormData(event.currentTarget).get("body");
          void action.run(() => accountRequest(`comments/${item.id}`, "PUT", { body, revision: item.revision }));
        }}>
          <label>Edit comment <textarea name="body" defaultValue={item.body} maxLength={2000} required /></label>
          <button disabled={action.busy}>Save edit</button>
        </form>}
        <button type="button" disabled={action.busy} onClick={() => void action.run(() =>
          accountRequest(`comments/${item.id}`, "DELETE"))}>Delete comment</button>
      </details> : state.data?.signedIn && <details>
        <summary>Report comment</summary>
        <form onSubmit={(event) => {
          event.preventDefault();
          const form = event.currentTarget;
          const reason = new FormData(form).get("reason");
          void action.run(async () => {
            await accountRequest(`comments/${item.id}/report`, "POST", { reason, revision: item.revision });
            form.reset();
          });
        }}>
          <Reason /><button disabled={action.busy}>Send comment report</button>
        </form>
      </details>}
    </article>)}
    {state.data?.nextCursor && <button type="button" onClick={() => setAfter(state.data?.nextCursor ?? "")}>Next comments</button>}
    {after && <button type="button" onClick={() => setAfter("")}>First comments</button>}
  </section>;
}

type ModerationRecord = { id: string; themeId: string; revision: string; body: string; reason: string; current: boolean };

export function CommentModeration() {
  const status = useAction();
  function decision(event: FormEvent<HTMLFormElement>, path: string, revision: string) {
    event.preventDefault();
    const action = ((event.nativeEvent as SubmitEvent).submitter as HTMLButtonElement | null)?.value;
    const reason = new FormData(event.currentTarget).get("reason");
    void status.run(() => accountRequest(path, "POST", { action, revision, reason }));
  }
  return <section>
    <h2>Comment moderation</h2>
    <ActionStatus {...status} />
    <h3>Pending comments</h3>
    <PagedList<ModerationRecord> path="moderation/comments" version={status.version}>{(item) => <>
      <a href={`/themes/${item.themeId}`}>Theme {item.themeId}</a>
      <p className="comment-body">{item.body}</p>
      <form onSubmit={(event) => decision(event, `moderation/comments/${item.id}`, item.revision)}>
        <Reason />{item.current && <button value="approve" disabled={status.busy}>Approve comment</button>}
        <button value="hide" disabled={status.busy}>Reject comment</button>
      </form>
    </>}</PagedList>
    <h3>Comment reports</h3>
    <PagedList<ModerationRecord> path="moderation/comment-reports" version={status.version}>{(item) => <>
      <a href={`/themes/${item.themeId}`}>Theme {item.themeId}</a>
      <p className="comment-body">{item.body}</p><p>{item.reason}</p>
      <form onSubmit={(event) => decision(event, `moderation/comment-reports/${item.id}`, item.revision)}>
        <Reason /><button value="resolve" disabled={status.busy}>Resolve comment report</button>
        {item.current && <button value="hide" disabled={status.busy}>Remove reported comment</button>}
      </form>
    </>}</PagedList>
  </section>;
}
