import { useCallback, useEffect, useState } from "react";
import { api, errorText } from "./api";
import { Copies } from "./Copies";
import { formatBytes } from "./format";

export interface Account {
  id: string;
  email: string;
  used: number;
  /** 0 means no limit. */
  limit: number;
  problem?: "reconnect" | "unavailable";
}

export interface AccountsAnswer {
  accounts: Account[];
  canConnect: boolean;
}

const signInProblems: Record<string, string> = {
  cancelled: "You cancelled the Google sign-in.",
  expired: "That Google sign-in took too long. Try again.",
  failed:
    "Google didn't give access. Try again and allow access to Google Drive.",
};

/** Reads the result Google's sign-in left in the address, and clears it. */
function takeSignInProblem(): string {
  const result = new URLSearchParams(location.search).get("google");
  if (result) history.replaceState(null, "", location.pathname);
  return signInProblems[result ?? ""] ?? "";
}

export function Accounts() {
  const [answer, setAnswer] = useState<AccountsAnswer>();
  const [problem, setProblem] = useState("");

  const load = useCallback(async () => {
    try {
      setAnswer(await (await api("/accounts")).json());
    } catch (error) {
      setProblem(errorText(error));
    }
  }, []);

  useEffect(() => {
    const signInProblem = takeSignInProblem();
    if (signInProblem) setProblem(signInProblem);
    load();
  }, [load]);

  async function connect() {
    try {
      const { url } = await (
        await api("/google/connect", { method: "POST" })
      ).json();
      location.assign(url);
    } catch (error) {
      setProblem(errorText(error));
    }
  }

  async function disconnect(account: Account) {
    if (
      !confirm(`Disconnect ${account.email}? Its files stay in Google Drive.`)
    )
      return;
    try {
      await api(`/accounts/${encodeURIComponent(account.id)}`, {
        method: "DELETE",
      });
      await load();
    } catch (error) {
      setProblem(errorText(error));
    }
  }

  return (
    <section>
      <h2>Accounts</h2>
      {problem && <p role="alert">{problem}</p>}
      {!answer && !problem && <p role="status">Loading accounts…</p>}
      <ul className="accounts">
        {answer?.accounts.map((account) => (
          <li key={account.id}>
            <strong>{account.email}</strong>
            <Space account={account} />
            <button type="button" onClick={() => disconnect(account)}>
              Disconnect
            </button>
          </li>
        ))}
      </ul>
      {answer && !answer.canConnect && (
        <p>
          To connect a Google account, set GOOGLE_CLIENT_ID and
          GOOGLE_CLIENT_SECRET in .env and restart Trove.
        </p>
      )}
      {answer?.canConnect && (
        <button type="button" onClick={connect}>
          Connect a Google account
        </button>
      )}
      {answer && <Copies accounts={answer.accounts} />}
    </section>
  );
}

function Space({ account }: { account: Account }) {
  if (account.problem === "reconnect")
    return <span>Google signed this account out. Connect it again.</span>;
  if (account.problem) return <span>Can't reach this account right now.</span>;
  if (account.limit === 0) return <span>{formatBytes(account.used)} used</span>;
  const free = Math.max(0, account.limit - account.used);
  return (
    <>
      <meter
        aria-label={`Space used in ${account.email}`}
        max={account.limit}
        value={account.used}
      />
      <span>
        {formatBytes(free)} free of {formatBytes(account.limit)}
      </span>
    </>
  );
}
