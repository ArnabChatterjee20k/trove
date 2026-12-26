import { useEffect, useState } from "react";
import { ApiError, api, errorText } from "./api";
import { Login } from "./Login";

type Session =
  { state: "checking" | "out" | "in" } | { state: "failed"; problem: string };

export function App() {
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
      <h1>Trove</h1>
      {session.state === "checking" && <p role="status">Connecting…</p>}
      {session.state === "failed" && <p role="alert">{session.problem}</p>}
      {session.state === "out" && (
        <Login onLogin={() => setSession({ state: "in" })} />
      )}
      {session.state === "in" && (
        <>
          <p>You're logged in. No Google account is connected yet.</p>
          <button type="button" onClick={logout}>
            Log out
          </button>
        </>
      )}
    </main>
  );
}
