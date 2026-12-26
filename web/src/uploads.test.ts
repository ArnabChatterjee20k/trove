import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { Uploads } from "./uploads";

const pieceSize = 4;

/** A small stand-in for the server, with faults to order. */
class Server {
  stored = "";
  starts = 0;
  deleted = 0;
  /** What to do with the next requests; "ok" when empty. */
  faults: (
    | "ok"
    | "busy"
    | "lost answer"
    | "cut answer"
    | "offline"
    | "gone"
    | "full"
  )[] = [];

  fetch = async (path: string, init: RequestInit = {}) => {
    init.signal?.throwIfAborted();
    const fault = this.faults.shift() ?? "ok";
    if (fault === "offline") throw new TypeError("network");
    if (fault === "busy") return answer(503, { error: "Busy." });
    if (fault === "full") return answer(507, { error: "No space." });
    if (fault === "gone") {
      this.stored = "";
      return answer(410, { error: "Start again." });
    }
    if (path === "/api/sync") return answer(200, { problems: [] });
    if (path === "/api/folders") {
      const { accountId, parentId, name, size } = JSON.parse(String(init.body));
      this.folders.push(`${accountId}:${parentId}/${name} ${size}`);
      return answer(200, { accountId: "roomy", id: `${parentId}/${name}` });
    }
    if (init.method === "DELETE") {
      this.deleted++;
      return new Response(null, { status: 204 });
    }
    if (init.method === "POST") {
      this.starts++;
      const { accountId, folderId, name } = JSON.parse(String(init.body));
      this.targets.push(`${accountId}:${folderId}/${name}`);
      this.size = JSON.parse(String(init.body)).size;
      if (this.finished)
        return answer(200, {
          received: this.size,
          done: true,
          unchanged: true,
        });
    }
    // The real server forgets an upload once it is finished.
    if (init.method !== "POST" && this.finished)
      return answer(410, { error: "Start again." });
    if (init.method === "PUT") {
      expect(path).toBe(`/api/uploads/u?offset=${this.stored.length}`);
      this.stored += new TextDecoder().decode(init.body as ArrayBuffer);
      this.finished = this.stored.length === this.size;
      if (fault === "lost answer") throw new TypeError("network");
      if (fault === "cut answer") return new Response('{"id": "u", "rec');
    }
    return answer(200, {
      id: "u",
      received: this.stored.length,
      done: init.method !== "POST" && this.stored.length === this.size,
      pieceSize,
    });
  };

  finished = false;
  folders: string[] = [];
  targets: string[] = [];
  private size = 0;
}

function answer(status: number, body: object) {
  return new Response(JSON.stringify(body), { status });
}

let server: Server;
let uploads: Uploads;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  server = new Server();
  vi.stubGlobal("fetch", server.fetch);
  uploads = new Uploads();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function add(content: string) {
  uploads.add([new File([content], "a.txt")], { accountId: "", folderId: "" });
}

/** Waits for a state, skipping pauses between attempts. */
async function until(state: string) {
  await vi.waitFor(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
    expect(uploads.list()[0]?.state).toBe(state);
  });
}

test.each([
  ["nothing goes wrong", []],
  ["the server is busy", ["busy", "ok", "busy", "busy", "busy"]],
  ["answers get lost", ["ok", "lost answer", "ok", "lost answer"]],
  ["the last answer gets lost", ["ok", "ok", "ok", "lost answer"]],
  ["an answer is cut off", ["ok", "cut answer"]],
  ["the network is gone for a while", ["ok", "offline", "offline", "offline"]],
  ["the upload has to start again", ["ok", "ok", "gone"]],
] as const)("arrives whole when %s", async (_, faults) => {
  server.faults = [...faults];
  add("0123456789");
  await until("done");
  expect(server.stored).toBe("0123456789");
});

test("sends an empty file", async () => {
  add("");
  await until("done");
});

test("a full account fails at once and can be retried", async () => {
  server.faults = ["full"];
  add("0123");
  await until("failed");
  expect(uploads.list()[0]?.problem).toBe("No space.");
  expect(server.starts).toBe(0);
  uploads.retry(1);
  await until("done");
  expect(uploads.list()[0]?.problem).toBeUndefined();
});

test("gives up when Google stays unreachable", async () => {
  server.faults = Array(50).fill("busy");
  add("0123");
  await until("failed");
});

test("cancelling tells the server", async () => {
  server.faults = ["ok", "busy"];
  add("0123");
  await vi.waitFor(() => expect(uploads.list()[0]?.state).toBe("retrying"));
  uploads.cancel(1);
  await vi.waitFor(() => expect(server.deleted).toBe(1));
  expect(uploads.list()).toEqual([]);
  expect(server.stored).toBe("");
});

test("many lost answers are fine while pieces arrive", async () => {
  server.faults = ["ok", ...Array(15).fill(["lost answer", "ok"]).flat()];
  add("x".repeat(15 * pieceSize));
  await until("done");
});

test("a file that was there before is not called uploaded", async () => {
  server.finished = true;
  add("0123");
  await until("unchanged");
});

test("says so when the file can't be read any more", async () => {
  const file = new File(["0123"], "a.txt");
  file.slice = () =>
    ({
      arrayBuffer: () => Promise.reject(new DOMException("changed")),
    }) as never;
  uploads.add([file], { accountId: "", folderId: "" });
  await until("failed");
  expect(uploads.list()[0]?.problem).toContain("Choose it again");
});

function inFolder(path: string) {
  const file = new File([""], path.split("/").at(-1) ?? "");
  Object.defineProperty(file, "webkitRelativePath", { value: path });
  return file;
}

test("a folder keeps its folders, each made once", async () => {
  server.faults = ["offline", "ok", "busy"];
  uploads.add(
    [
      inFolder("Trip/a.txt"),
      inFolder("Trip/Day 1/b.txt"),
      inFolder("Trip/Day 1/c.txt"),
      inFolder("Trip/.DS_Store"),
    ],
    { accountId: "", folderId: "" },
  );
  await vi.waitFor(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
    expect(server.targets.toSorted()).toEqual([
      "roomy:/Trip/Day 1/b.txt",
      "roomy:/Trip/Day 1/c.txt",
      "roomy:/Trip/a.txt",
    ]);
  });
  expect(server.folders).toEqual([":/Trip 0", "roomy:/Trip/Day 1 0"]);
  expect(uploads.list()[1]?.name).toBe("Trip/Day 1/b.txt");
});

test("cancelling all stops everything and keeps what is done", async () => {
  add("");
  await until("done");
  server.faults = Array(50).fill("busy");
  for (const _ of Array(5)) add("0123");
  await vi.waitFor(() =>
    expect(uploads.list().some(({ state }) => state === "retrying")).toBe(true),
  );
  uploads.cancelAll();
  await vi.advanceTimersByTimeAsync(300_000);
  expect(uploads.list().map(({ state }) => state)).toEqual(["done"]);
  expect(server.starts).toBe(1);
});

test("trying all again looks for the folders again", async () => {
  // Two files find their folder, and then there is no space for them.
  server.faults = ["ok", "ok", "full", "full"];
  uploads.add([inFolder("Trip/a.txt"), inFolder("Trip/b.txt")], {
    accountId: "",
    folderId: "",
  });
  await until("failed");
  uploads.retryAll();
  await vi.waitFor(async () => {
    await vi.advanceTimersByTimeAsync(30_000);
    expect(new Set(server.targets)).toEqual(
      new Set(["roomy:/Trip/a.txt", "roomy:/Trip/b.txt"]),
    );
  });
  expect(server.folders).toEqual([":/Trip 0", ":/Trip 0"]);
});
