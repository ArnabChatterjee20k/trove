import { useSyncExternalStore } from "react";
import { ApiError, api, errorText } from "./api";

export interface Target {
  /** Empty: Trove picks the account with the most space. */
  accountId: string;
  /** Empty: the top folder. */
  folderId: string;
}

export interface Upload {
  id: number;
  name: string;
  size: number;
  sent: number;
  state: "waiting" | "sending" | "retrying" | "done" | "unchanged" | "failed";
  problem?: string;
}

interface Progress {
  id: string;
  received: number;
  done: boolean;
  unchanged?: boolean | undefined;
  pieceSize?: number;
}

const atOnce = 2;
const maxFailures = 8;
const maxStarts = 3;

/** Uploads files one after another, outside React so changing pages is fine. */
export class Uploads {
  #uploads: readonly Upload[] = [];
  #work = new Map<
    number,
    { file: File; target: Target; stop: AbortController }
  >();
  #listeners = new Set<() => void>();
  #running = 0;
  #lastId = 0;

  readonly list = () => this.#uploads;

  readonly subscribe = (listener: () => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  add(files: Iterable<File>, target: Target) {
    const added = [...files].map((file): Upload => {
      const id = ++this.#lastId;
      this.#work.set(id, { file, target, stop: new AbortController() });
      return {
        id,
        name: file.name,
        size: file.size,
        sent: 0,
        state: "waiting",
      };
    });
    this.#set([...this.#uploads, ...added]);
    this.#next();
  }

  retry(id: number) {
    this.#update(id, { state: "waiting", problem: undefined });
    this.#next();
  }

  cancel(id: number) {
    this.#work.get(id)?.stop.abort();
    this.#work.delete(id);
    this.#set(this.#uploads.filter((upload) => upload.id !== id));
  }

  clearFinished() {
    for (const upload of this.#uploads)
      if (!isActive(upload)) this.#work.delete(upload.id);
    this.#set(this.#uploads.filter(isActive));
  }

  #set(uploads: readonly Upload[]) {
    this.#uploads = uploads;
    for (const listener of this.#listeners) listener();
  }

  #update(
    id: number,
    change: Partial<Omit<Upload, "problem">> & { problem?: string | undefined },
  ) {
    this.#set(
      this.#uploads.map((upload) => {
        if (upload.id !== id) return upload;
        const { problem, ...rest } = { ...upload, ...change };
        return problem === undefined ? rest : { ...rest, problem };
      }),
    );
  }

  #next() {
    while (this.#running < atOnce) {
      const next = this.#uploads.find(({ state }) => state === "waiting");
      if (!next) return;
      this.#running++;
      this.#update(next.id, { state: "sending" });
      this.#run(next.id).finally(() => {
        this.#running--;
        this.#next();
      });
    }
  }

  async #run(id: number) {
    const work = this.#work.get(id);
    if (!work) return;
    const { file, target, stop } = work;
    try {
      const { unchanged } = await send(file, target, stop.signal, (change) =>
        this.#update(id, change),
      );
      this.#work.delete(id);
      this.#update(id, {
        state: unchanged ? "unchanged" : "done",
        sent: file.size,
      });
    } catch (error) {
      if (!stop.signal.aborted)
        this.#update(id, { state: "failed", problem: errorText(error) });
    }
  }
}

export function isActive({ state }: Upload): boolean {
  return state === "waiting" || state === "sending" || state === "retrying";
}

/** Sends one file. The server says what arrived; this only follows. */
async function send(
  file: File,
  target: Target,
  signal: AbortSignal,
  report: (change: Pick<Upload, "state"> & { sent?: number }) => void,
): Promise<Progress> {
  let failures = 0;
  let sentAll = false;

  /** Counts a failure and waits, or gives up. */
  async function pause(error: unknown) {
    const temporary =
      error instanceof ApiError && (error.status === 0 || error.status === 503);
    if (signal.aborted || !temporary || ++failures > maxFailures) throw error;
    report({ state: "retrying" });
    await sleep(Math.min(2 ** (failures - 1), 30) * 1000, signal);
  }

  for (let starts = 1; ; starts++) {
    let upload: Progress | undefined;
    try {
      while (!upload) {
        try {
          upload = await call("/uploads", {
            method: "POST",
            body: JSON.stringify({
              ...target,
              name: file.name,
              type: file.type,
              size: file.size,
              modified: file.lastModified,
            }),
            signal,
          });
        } catch (error) {
          await pause(error);
        }
      }
      const { id, pieceSize = 0 } = upload;
      let progress = upload;
      while (!progress.done) {
        const offset = progress.received;
        const end = Math.min(offset + pieceSize, file.size);
        report({ state: "sending", sent: offset });
        try {
          const body = await read(file, offset, end);
          sentAll ||= end === file.size;
          progress = await call(`/uploads/${id}?offset=${offset}`, {
            method: "PUT",
            body,
            signal,
          });
          if (progress.received === offset && !progress.done)
            throw new ApiError(503, "Google isn't accepting this file.");
        } catch (error) {
          await pause(error);
          // The piece may have arrived although its answer did not.
          progress = await call(`/uploads/${id}`, { signal }).catch(
            (problem) => {
              if (problem instanceof ApiError && problem.status === 410)
                throw problem;
              return progress;
            },
          );
        }
        if (progress.received > offset) failures = 0;
      }
      // The server forgets a finished upload. If its last answer was lost, the
      // file is found "unchanged", but it is this upload that put it there.
      return { ...progress, unchanged: progress.unchanged && !sentAll };
    } catch (error) {
      if (signal.aborted && upload?.id)
        api(`/uploads/${upload.id}`, { method: "DELETE" }).catch(() => {});
      const startAgain = error instanceof ApiError && error.status === 410;
      if (signal.aborted || !startAgain || starts === maxStarts) throw error;
    }
  }
}

async function call(path: string, init: RequestInit): Promise<Progress> {
  const response = await api(path, init);
  try {
    return await response.json();
  } catch (cause) {
    if (init.signal?.aborted) throw cause;
    throw new ApiError(0, "The connection to the server was lost.");
  }
}

async function read(file: File, start: number, end: number) {
  try {
    return await file.slice(start, end).arrayBuffer();
  } catch {
    throw new ApiError(
      400,
      "This file can't be read any more. Choose it again.",
    );
  }
}

function sleep(milliseconds: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", stop);
      resolve();
    }, milliseconds);
    function stop() {
      clearTimeout(timer);
      reject(signal.reason);
    }
    signal.addEventListener("abort", stop, { once: true });
  });
}

export const uploads = new Uploads();

window.addEventListener("beforeunload", (event) => {
  if (uploads.list().some(isActive)) event.preventDefault();
});

export function useUploads(): readonly Upload[] {
  return useSyncExternalStore(uploads.subscribe, uploads.list);
}
