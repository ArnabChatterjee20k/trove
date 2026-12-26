import { formatBytes } from "./format";
import { isActive, type Upload, uploads, useUploads } from "./uploads";

function stateText({ state, sent, size, problem }: Upload): string {
  switch (state) {
    case "waiting":
      return "Waiting";
    case "sending":
      return `${formatBytes(sent)} of ${formatBytes(size)}`;
    case "retrying":
      return "Connection lost, trying again…";
    case "done":
      return "Uploaded";
    case "unchanged":
      return "Already there";
    case "failed":
      return problem ?? "Failed";
  }
}

// A folder can hold thousands of files, so only the most interesting are shown.
const mostShown = 10;
const order: Upload["state"][] = [
  "failed",
  "retrying",
  "sending",
  "waiting",
  "done",
  "unchanged",
];

function count(list: readonly Upload[]): string {
  const of = (state: Upload["state"]) =>
    list.filter((upload) => upload.state === state).length;
  return [
    `${of("done")} uploaded`,
    of("unchanged") && `${of("unchanged")} already there`,
    of("failed") && `${of("failed")} failed`,
  ]
    .filter(Boolean)
    .join(", ");
}

export function UploadList() {
  const list = useUploads();
  if (list.length === 0) return null;
  const active = list.filter(isActive).length;
  const failed = list.filter(({ state }) => state === "failed").length;
  const shown = order
    .flatMap((state) => list.filter((upload) => upload.state === state))
    .slice(0, mostShown);

  return (
    <section className="uploads" aria-label="Uploads">
      <div>
        <strong>
          {active > 0 ? `${active} of ${list.length} to go` : count(list)}
        </strong>
        {active > 1 && (
          <button type="button" onClick={() => uploads.cancelAll()}>
            Cancel all
          </button>
        )}
        {active === 0 && failed > 1 && (
          <button type="button" onClick={() => uploads.retryAll()}>
            Try all again
          </button>
        )}
        {active === 0 && (
          <button type="button" onClick={() => uploads.clearFinished()}>
            Close
          </button>
        )}
      </div>
      <ul>
        {shown.map((upload) => (
          <li key={upload.id}>
            <span>{upload.name}</span>
            <small>{stateText(upload)}</small>
            {isActive(upload) && (
              <>
                <progress
                  aria-label={upload.name}
                  max={upload.size || 1}
                  value={upload.sent}
                />
                <button
                  type="button"
                  aria-label={`Cancel ${upload.name}`}
                  onClick={() => uploads.cancel(upload.id)}
                >
                  Cancel
                </button>
              </>
            )}
            {upload.state === "failed" && (
              <div>
                <button
                  type="button"
                  aria-label={`Try ${upload.name} again`}
                  onClick={() => uploads.retry(upload.id)}
                >
                  Try again
                </button>{" "}
                <button
                  type="button"
                  aria-label={`Remove ${upload.name}`}
                  onClick={() => uploads.cancel(upload.id)}
                >
                  Remove
                </button>
              </div>
            )}
          </li>
        ))}
      </ul>
      {list.length > shown.length && (
        <small>and {list.length - shown.length} more</small>
      )}
    </section>
  );
}
