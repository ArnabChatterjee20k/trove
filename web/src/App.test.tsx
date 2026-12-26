import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { App } from "./App";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function answer(status: number, error: string) {
  return new Response(JSON.stringify({ error }), { status });
}

test("shows the server's reason when a login fails", async () => {
  vi.stubGlobal("fetch", async (path: string) =>
    path === "/api/login"
      ? answer(429, "Too many wrong passwords.")
      : answer(401, "Log in first."),
  );
  render(<App />);
  fireEvent.change(await screen.findByLabelText("Password"), {
    target: { value: "guess" },
  });
  const button = screen.getByRole<HTMLButtonElement>("button");
  fireEvent.click(button);
  expect((await screen.findByRole("alert")).textContent).toBe(
    "Too many wrong passwords.",
  );
  await waitFor(() => expect(button.disabled).toBe(false));
});

test("says when the server cannot be reached", async () => {
  vi.stubGlobal("fetch", async () => {
    throw new TypeError("network");
  });
  render(<App />);
  expect((await screen.findByRole("alert")).textContent).toMatch(
    /Can't reach the server/,
  );
});
