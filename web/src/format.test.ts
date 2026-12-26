import { expect, test } from "vitest";
import { formatBytes } from "./format";

test.each([
  [0, "0 B"],
  [1023, "1023 B"],
  [1024, "1 KB"],
  [1536, "1.5 KB"],
  [15 * 1024 ** 3, "15 GB"],
  [3000 * 1024 ** 4, "3000 TB"],
])("%d bytes is %s", (bytes, text) => {
  expect(formatBytes(bytes)).toBe(text);
});
