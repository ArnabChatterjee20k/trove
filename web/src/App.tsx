import { useEffect, useState } from "react";

type Server = "checking" | "ready" | "unreachable";

const messages: Record<Server, string> = {
  checking: "Connecting…",
  ready: "The server is running. Google sign-in comes next.",
  unreachable: "Can't reach the server. Check that it is running, then reload.",
};

export function App() {
  const [server, setServer] = useState<Server>("checking");

  useEffect(() => {
    const stop = new AbortController();
    fetch("/api/health", { signal: stop.signal })
      .then((response) => setServer(response.ok ? "ready" : "unreachable"))
      .catch(() => {
        if (!stop.signal.aborted) setServer("unreachable");
      });
    return () => stop.abort();
  }, []);

  return (
    <main>
      <h1>Memorylane</h1>
      <p role="status">{messages[server]}</p>
    </main>
  );
}
