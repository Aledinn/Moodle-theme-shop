export async function accountRequest<T>(path: string, method = "GET", data?: object | string, signal?: AbortSignal): Promise<T> {
  const response = await fetch(`/api/account/${path}`, {
    method,
    signal,
    headers: data ? { "Content-Type": "application/json" } : undefined,
    body: typeof data === "string" ? data : data ? JSON.stringify(data) : undefined,
  });
  if (!response.ok) {
    const message = (await response.json().catch(() => null))?.error;
    throw new Error(typeof message === "string" ? message : "Could not reach the account service.");
  }
  return response.status === 204 ? undefined as T : response.json();
}
