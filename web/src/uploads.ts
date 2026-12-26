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

/** Finds out where a file goes, making its folders if needed. */
type Resolve = () => Promise<Target>;

interface Work {
  file: File;
  folders: Folders;
  path: readonly string[];
  stop: AbortController;
}

// Files the computer makes for itself in every folder.
const clutter = new Set([".DS_Store", "Thumbs.db", "desktop.ini"]);

const atOnce = 3;
const maxFailures = 8;
const maxStarts = 3;

/** Uploads files one after another, outside React so changing pages is fine. */
export class Uploads {
  #uploads: readonly Upload[] = [];
  #work = new Map<number, Work>();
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

  /** Files from a chosen folder keep their folders inside the target. */
  add(chosen: Iterable<File>, target: Target) {
    const files = [...chosen].filter(
      (file) => !file.webkitRelativePath || !clutter.has(file.name),
    );
    const folders = new Folders(
      target,
      files.reduce((sum, file) => sum + file.size, 0),
    );
    const added = files.map((file): Upload => {
      const id = ++this.#lastId;
      // Old browsers don't have the path at all.
      const path = (file.webkitRelativePath || "").split("/").slice(0, -1);
      this.#work.set(id, { file, folders, path, stop: new AbortController() });
      return {
        id,
        name: file.webkitRelativePath || file.name,
        size: file.size,
        sent: 0,
        state: "waiting",
      };
    });
    this.#set([...this.#uploads, ...added]);
    this.#next();
  }

  retry(id: number) {
    this.#retry([id]);
  }

  retryAll() {
    const failed = this.#uploads.filter(({ state }) => state === "failed");
    this.#retry(failed.map(({ id }) => id));
  }

  #retry(ids: number[]) {
    // The folders may be gone, so look for them again.
    for (const id of ids) this.#work.get(id)?.folders.forget();
    for (const id of ids)
      this.#update(id, { state: "waiting", problem: undefined });
    this.#next();
  }

  cancel(id: number) {
    this.#work.get(id)?.stop.abort();
    this.#work.delete(id);
    this.#set(this.#uploads.filter((upload) => upload.id !== id));
  }

  cancelAll() {
    const active = this.#uploads.filter(isActive);
    this.#set(this.#uploads.filter((upload) => !isActive(upload)));
    for (const { id } of active) this.cancel(id);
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
    const { file, folders, path, stop } = work;
    try {
      const { unchanged } = await send(
        file,
        () => folders.find(path),
        stop.signal,
        (change) => this.#update(id, change),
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

/** The folders of one upload. Each is made once, when a file first needs it. */
class Folders {
  #top: Target;
  #size: number;
  #found = new Map<string, Promise<Target>>();

  constructor(top: Target, size: number) {
    this.#top = top;
    this.#size = size;
  }

  forget() {
    this.#found.clear();
  }

  find(path: readonly string[]): Promise<Target> {
    if (path.length === 0) return Promise.resolve(this.#top);
    const key = path.join("/");
    const known = this.#found.get(key);
    if (known) return known;
    const found = this.#make(path);
    this.#found.set(key, found);
    // Makes trying again help.
    found.catch(() => {
      if (this.#found.get(key) === found) this.#found.delete(key);
    });
    return found;
  }

  async #make(path: readonly string[]): Promise<Target> {
    // A folder made on another device must be found, not made twice.
    if (path.length === 1) await api("/sync", { method: "POST" });
    const parent = await this.find(path.slice(0, -1));
    return makeFolder(parent, path.at(-1) ?? "", this.#size);
  }
}

/** Makes a folder, or finds the one that is already there. */
export async function makeFolder(
  { accountId, folderId }: Target,
  name: string,
  size = 0,
): Promise<Target> {
  const folder: { accountId: string; id: string } = await json("/folders", {
    method: "POST",
    body: JSON.stringify({ accountId, parentId: folderId, name, size }),
  });
  return { accountId: folder.accountId, folderId: folder.id };
}

export function isActive({ state }: Upload): boolean {
  return state === "waiting" || state === "sending" || state === "retrying";
}

/** Sends one file. The server says what arrived; this only follows. */
async function send(
  file: File,
  resolve: Resolve,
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
          const target = await resolve();
          signal.throwIfAborted();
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

const call = json<Progress>;

async function json<T>(path: string, init: RequestInit): Promise<T> {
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
