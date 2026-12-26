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

export function UploadList() {
  const list = useUploads();
  if (list.length === 0) return null;
  const active = list.filter(isActive).length;

  return (
    <section className="uploads" aria-label="Uploads">
      <div>
        <strong>
          {active > 0 ? `Uploading ${active} of ${list.length}` : "Uploads"}
        </strong>
        {active === 0 && (
          <button type="button" onClick={() => uploads.clearFinished()}>
            Close
          </button>
        )}
      </div>
      <ul>
        {list.map((upload) => (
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
    </section>
  );
}
