import { useEffect, useState } from "react";
import { Accounts } from "./Accounts";
import { ApiError, api, errorText } from "./api";
import { Files } from "./Files";
import { Login } from "./Login";
import { Link, usePath } from "./router";
import { Trash } from "./Trash";
import { UploadList } from "./UploadList";

type Session =
  { state: "checking" | "out" | "in" } | { state: "failed"; problem: string };

export function App() {
  const path = usePath();
  const [session, setSession] = useState<Session>({ state: "checking" });

  useEffect(() => {
    const stop = new AbortController();
    api("/session", { signal: stop.signal })
      .then(() => setSession({ state: "in" }))
      .catch((error) => {
        if (stop.signal.aborted) return;
        if (error instanceof ApiError && error.status === 401)
          setSession({ state: "out" });
        else setSession({ state: "failed", problem: errorText(error) });
      });
    return () => stop.abort();
  }, []);

  async function logout() {
    try {
      await api("/logout", { method: "POST" });
      setSession({ state: "out" });
    } catch (error) {
      setSession({ state: "failed", problem: errorText(error) });
    }
  }

  return (
    <main>
      <header>
        <h1>Trove</h1>
        {session.state === "in" && (
          <nav>
            <Link to="/">Files</Link>
            <Link to="/trash">Trash</Link>
            <Link to="/accounts">Accounts</Link>
            <button type="button" onClick={logout}>
              Log out
            </button>
          </nav>
        )}
      </header>
      {session.state === "checking" && <p role="status">Connecting…</p>}
      {session.state === "failed" && <p role="alert">{session.problem}</p>}
      {session.state === "out" && (
        <Login onLogin={() => setSession({ state: "in" })} />
      )}
      {session.state === "in" && <Page path={path} />}
      {session.state === "in" && <UploadList />}
    </main>
  );
}

function Page({ path }: { path: string }) {
  if (path === "/accounts") return <Accounts />;
  if (path === "/trash") return <Trash />;
  return <Files path={path} />;
}
