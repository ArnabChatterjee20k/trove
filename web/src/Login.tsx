import { type FormEvent, useState } from "react";
import { api, errorText } from "./api";

export function Login({ onLogin }: { onLogin: () => void }) {
  const [password, setPassword] = useState("");
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setProblem("");
    try {
      await api("/login", {
        method: "POST",
        body: JSON.stringify({ password }),
      });
      onLogin();
    } catch (error) {
      setProblem(errorText(error));
      setBusy(false);
    }
  }

  return (
    <form onSubmit={submit}>
      <label>
        Password
        <input
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(event) => setPassword(event.target.value)}
        />
      </label>
      <button type="submit" disabled={busy}>
        Log in
      </button>
      {problem && <p role="alert">{problem}</p>}
    </form>
  );
}
