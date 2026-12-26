import { useEffect, useState } from "react";
import type { Account, AccountsAnswer } from "./Accounts";
import { api, errorText } from "./api";
import type { File } from "./Files";
import { times } from "./format";
import { Link } from "./router";

interface Copy {
  accountId: string;
  folderId: string;
  /** Empty when the folder is gone. */
  name: string;
  toAccountId: string;
  completeAt?: string;
  running: boolean;
  copied: number;
  left: number;
  skipped: number;
  problem?: string;
}

const copyPath = (accountId: string, folderId: string) =>
  `/accounts/${encodeURIComponent(accountId)}/files/${encodeURIComponent(folderId)}/copy`;

/** Every folder with a second copy, and how far each copy is. */
export function Copies({ accounts }: { accounts: Account[] }) {
  const [copies, setCopies] = useState<Copy[]>([]);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const [loadProblem, setLoadProblem] = useState("");
  const [asked, setAsked] = useState(0);

  useEffect(() => {
    const stop = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function load() {
      try {
        const response = await api("/copies", { signal: stop.signal });
        const answer: { copies: Copy[]; busy: boolean } = await response.json();
        setCopies(answer.copies);
        setBusy(answer.busy);
        setLoadProblem("");
        again(answer.busy ? 1000 : 30_000); // it also runs by itself
      } catch (error) {
        if (stop.signal.aborted) return;
        setLoadProblem(errorText(error));
        again(3000);
      }
    }
    function again(after: number) {
      if (!stop.signal.aborted) timer = setTimeout(load, after);
    }
    load();
    return () => {
      stop.abort();
      clearTimeout(timer);
    };
  }, [asked, accounts]);

  async function run(path: string, method: string) {
    setProblem("");
    try {
      await api(path, { method });
      setAsked((count) => count + 1);
    } catch (error) {
      setProblem(errorText(error));
    }
  }

  function stopCopy(copy: Copy) {
    if (confirm("Stop keeping this copy? The files copied so far stay."))
      run(copyPath(copy.accountId, copy.folderId), "DELETE");
  }

  const email = (id: string) => accounts.find((a) => a.id === id)?.email ?? id;
  const shown = problem || loadProblem;
  if (copies.length === 0 && !shown) return null;
  return (
    <>
      <h2>Second copies</h2>
      {shown && <p role="alert">{shown}</p>}
      <ul className="accounts">
        {copies.map((copy) => (
          <li key={`${copy.accountId}/${copy.folderId}`}>
            <strong>{copy.name || "A deleted folder"}</strong>
            <span>
              From {email(copy.accountId)} to {email(copy.toAccountId)}
            </span>
            <span role="status">{progress(copy)}</span>
            {copy.problem && <span role="alert">{copy.problem}</span>}
            {copy.skipped > 0 && (
              <small>
                Not copied: {copy.skipped} Google Docs or similar, which only
                exist online.
              </small>
            )}
            <button type="button" onClick={() => stopCopy(copy)}>
              Stop copying
            </button>
          </li>
        ))}
      </ul>
      {copies.length > 0 && (
        <button
          type="button"
          disabled={busy}
          onClick={() => run("/copies", "POST")}
        >
          {busy ? "Copying…" : "Copy changes now"}
        </button>
      )}
    </>
  );
}

function progress({ running, copied, left, completeAt }: Copy): string {
  if (running)
    return left > 0 ? `${copied} copied, ${left} to go` : "Looking for changes";
  if (completeAt) return `Complete on ${times.format(new Date(completeAt))}`;
  return "Not complete yet";
}

/** A button that becomes the choice of the account for a second copy. */
export function KeepCopy({ folder }: { folder: File }) {
  const [others, setOthers] = useState<Account[]>();
  const [current, setCurrent] = useState<Account>();
  const [state, setState] = useState<"" | "busy" | "started">("");
  const [problem, setProblem] = useState("");

  async function run(step: () => Promise<"" | "started">) {
    setState("busy");
    setProblem("");
    try {
      setState(await step());
    } catch (error) {
      setProblem(errorText(error));
      setState("");
    }
  }

  const choose = () =>
    run(async () => {
      const { accounts }: AccountsAnswer = await (
        await api("/accounts")
      ).json();
      const { copies }: { copies: Copy[] } = await (
        await api("/copies")
      ).json();
      const copy = copies.find(
        (c) => c.accountId === folder.accountId && c.folderId === folder.id,
      );
      setCurrent(accounts.find(({ id }) => id === copy?.toAccountId));
      setOthers(
        accounts.filter(
          ({ id }) => id !== folder.accountId && id !== copy?.toAccountId,
        ),
      );
      return "";
    });

  const keep = (toAccountId: string) =>
    run(async () => {
      await api(copyPath(folder.accountId, folder.id), {
        method: "PUT",
        body: JSON.stringify({ toAccountId }),
      });
      return "started";
    });

  if (state === "started")
    return (
      <p role="status">
        Trove is making the copy and adds changes every hour. See{" "}
        <Link to="/accounts">Accounts</Link>.
      </p>
    );
  return (
    <>
      {!others && (
        <button type="button" disabled={state === "busy"} onClick={choose}>
          Keep a second copy
        </button>
      )}
      {current && (
        <p>
          {current.email} has a copy.
          {others?.length !== 0 &&
            " If you choose another account, that copy stays but gets no more changes."}
        </p>
      )}
      {others?.length === 0 && !current && (
        <p>
          A second copy needs another account.{" "}
          <Link to="/accounts">Connect one</Link>
        </p>
      )}
      {others?.map(({ id, email }) => (
        <button
          key={id}
          type="button"
          disabled={state === "busy"}
          onClick={() => keep(id)}
        >
          Copy to {email}
        </button>
      ))}
      {problem && <p role="alert">{problem}</p>}
    </>
  );
}
