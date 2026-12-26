/** An answer from the server that says what went wrong. */
export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** Calls the server and throws an ApiError unless it succeeds. */
export async function api(path: string, init?: RequestInit): Promise<Response> {
  let response: Response;
  try {
    response = await fetch(`/api${path}`, init);
  } catch (cause) {
    if (init?.signal?.aborted) throw cause;
    throw new ApiError(
      0,
      "Can't reach the server. Check that it is running, then try again.",
    );
  }
  if (!response.ok) {
    const body: { error?: string } = await response.json().catch(() => ({}));
    throw new ApiError(
      response.status,
      body.error ?? `The server answered with status ${response.status}.`,
    );
  }
  return response;
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** Where the server has one file. */
export function fileAddress(file: { accountId: string; id: string }): string {
  return `/api/accounts/${encodeURIComponent(file.accountId)}/files/${encodeURIComponent(file.id)}`;
}
