export class AccountRequestError extends Error {
  constructor(message: string, public readonly status: number) {
    super(message);
    this.name = "AccountRequestError";
  }
}

export async function accountRequest<T>(path: string, method = "GET", data?: object | Blob, signal?: AbortSignal): Promise<T> {
  const response = await fetch(`/api/account/${path}`, {
    method,
    signal,
    headers: data ? { "Content-Type": "application/json" } : undefined,
    body: data instanceof Blob ? data : data ? JSON.stringify(data) : undefined,
  });
  if (!response.ok) {
    const message = (await response.json().catch(() => null))?.error;
    throw new AccountRequestError(typeof message === "string" ? message : "Could not reach the account service.", response.status);
  }
  return response.status === 204 ? undefined as T : response.json();
}
