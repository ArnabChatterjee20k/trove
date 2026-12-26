import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { App } from "./App";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

test("says when the server is running", async () => {
  vi.stubGlobal("fetch", async () => new Response('{"status":"ok"}'));
  render(<App />);
  expect(await screen.findByText(/server is running/)).toBeTruthy();
});

test("says when the server cannot be reached", async () => {
  vi.stubGlobal("fetch", async () => {
    throw new TypeError("network");
  });
  render(<App />);
  expect(await screen.findByText(/Can't reach the server/)).toBeTruthy();
});
