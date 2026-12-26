import { useEffect, useRef, useState } from "react";
import { api, errorText, fileAddress } from "./api";
import type { File } from "./Files";
import { formatBytes } from "./format";

/** Changes a file on the server. "file" only needs to say which one. */
export function change(
  file: Pick<File, "accountId" | "id">,
  what: { name: string } | { parentId: string } | "trash" | "restore",
): Promise<Response> {
  const path = `/accounts/${encodeURIComponent(file.accountId)}/files/${encodeURIComponent(file.id)}`;
  if (what === "trash") return api(path, { method: "DELETE" });
  if (what === "restore") return api(`${path}/restore`, { method: "POST" });
  return api(path, { method: "PATCH", body: JSON.stringify(what) });
}

/** What can be done with one file, shown over the page. */
export function FileMenu({
  file,
  onMove,
  onChanged,
  onClose,
}: {
  file: File;
  onMove: () => void;
  onChanged: () => void;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [name, setName] = useState(file.name);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");

  useEffect(() => {
    dialog.current?.showModal();
    dialog.current?.focus(); // not the name, which opens a phone's keyboard
  }, []);

  async function run(what: { name: string } | "trash") {
    setBusy(true);
    setProblem("");
    try {
      await change(file, what);
      onChanged();
      onClose();
    } catch (error) {
      setProblem(errorText(error));
      setBusy(false);
    }
  }

  return (
    <dialog
      ref={dialog}
      tabIndex={-1}
      aria-label={file.name}
      onClose={onClose}
      onCancel={(event) => busy && event.preventDefault()}
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          run({ name: name.trim() });
        }}
      >
        <label>
          Name
          <input
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </label>
        {problem && <p role="alert">{problem}</p>}
        <button
          type="submit"
          disabled={busy || !name.trim() || name.trim() === file.name}
        >
          Rename
        </button>
        {!file.webUrl && (
          <a
            className="button"
            href={`${fileAddress(file)}/${file.isFolder ? "zip" : "content"}`}
            download
          >
            {file.isFolder ? "Download as ZIP" : "Download"}
          </a>
        )}
        {!file.webUrl && !file.isFolder && <Versions file={file} />}
        <button type="button" disabled={busy} onClick={onMove}>
          Move to another folder
        </button>
        <button type="button" disabled={busy} onClick={() => run("trash")}>
          Move to trash
        </button>
        <button type="button" disabled={busy} onClick={onClose}>
          Close
        </button>
      </form>
    </dialog>
  );
}

interface Version {
  /** Set when the version is a file of its own, else "id". */
  fileId?: string;
  id?: string;
  modified: string;
  size: number;
  kept: boolean;
}

const times = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "short",
});

/** A button that becomes the list of earlier contents that Google still has. */
function Versions({ file }: { file: File }) {
  const [older, setOlder] = useState<Version[]>();
  const [state, setState] = useState<"" | "loading" | "failed">("");

  async function load() {
    setState("loading");
    try {
      const response = await api(
        `${fileAddress(file).slice("/api".length)}/versions`,
      );
      const { versions }: { versions: Version[] } = await response.json();
      setOlder(versions);
    } catch {
      setState("failed");
    }
  }

  if (!older)
    return (
      <>
        <button type="button" disabled={state === "loading"} onClick={load}>
          Older versions
        </button>
        {state === "failed" && (
          <p role="alert">Couldn't get the versions. Try again.</p>
        )}
      </>
    );
  if (older.length === 0) return <p>There are no older versions.</p>;
  return (
    <div className="versions">
      <strong>Older versions</strong>
      <ul>
        {older.map(({ fileId, id = "", modified, size }) => (
          <li key={fileId ?? id}>
            <a
              href={
                fileId
                  ? `${fileAddress({ accountId: file.accountId, id: fileId })}/content`
                  : `${fileAddress(file)}/versions/${encodeURIComponent(id)}`
              }
              download
            >
              {times.format(new Date(modified))}
            </a>{" "}
            <small>{formatBytes(size)}</small>
          </li>
        ))}
      </ul>
      {older.some(({ kept }) => !kept) && (
        <small>
          Google deletes an older version 30 days after it was replaced.
        </small>
      )}
    </div>
  );
}
