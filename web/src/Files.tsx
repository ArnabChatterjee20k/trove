import { useEffect, useState } from "react";
import type { AccountsAnswer } from "./Accounts";
import { api, errorText } from "./api";
import { formatBytes } from "./format";
import { Link } from "./router";

interface File {
  accountId: string;
  id: string;
  name: string;
  isFolder: boolean;
  size: number;
  modified: string;
  webUrl?: string;
}

interface Folder {
  path: { id: string; name: string }[];
  files: File[];
}

const encode = encodeURIComponent;
const folderPath = (account: string, id: string) =>
  `/folder/${encode(account)}/${encode(id)}`;

const dates = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });

export function Files({ path }: { path: string }) {
  const [, , account = "", folder = ""] = path
    .split("/")
    .map(decodeURIComponent);
  const [listing, setListing] = useState<Folder>();
  const [emails, setEmails] = useState<Map<string, string>>();
  const [problems, setProblems] = useState<string[]>([]);
  const [folderProblem, setFolderProblem] = useState("");
  const [synced, setSynced] = useState(false);

  useEffect(() => {
    api("/accounts")
      .then((response) => response.json())
      .then(({ accounts }: AccountsAnswer) =>
        setEmails(new Map(accounts.map(({ id, email }) => [id, email]))),
      )
      .catch((error) => setProblems([errorText(error)]));
    api("/sync", { method: "POST" })
      .then((response) => response.json())
      .then((answer: { problems: string[] }) => setProblems(answer.problems))
      .catch((error) => setProblems([errorText(error)]))
      .finally(() => setSynced(true));
  }, []);

  // Shows the saved list at once, and again when Google's changes are in.
  // biome-ignore lint/correctness/useExhaustiveDependencies: synced means "load again"
  useEffect(() => {
    const stop = new AbortController();
    const query = folder
      ? `?account=${encode(account)}&folder=${encode(folder)}`
      : "";
    api(`/files${query}`, { signal: stop.signal })
      .then((response) => response.json())
      .then((found: Folder) => {
        setListing(found);
        setFolderProblem("");
      })
      .catch((error) => {
        if (stop.signal.aborted) return;
        setListing({ path: [], files: [] });
        setFolderProblem(errorText(error));
      });
    return () => stop.abort();
  }, [account, folder, synced]);

  if (emails?.size === 0)
    return (
      <p>
        No Google account is connected yet.{" "}
        <Link to="/accounts">Connect one</Link>
      </p>
    );

  const empty = listing?.files.length === 0 && !folderProblem;
  return (
    <section>
      <nav aria-label="Folders" className="crumbs">
        <Link to="/">All files</Link>
        {listing?.path.map(({ id, name }) => (
          <Link key={id} to={folderPath(account, id)}>
            {name}
          </Link>
        ))}
      </nav>
      {[...problems, folderProblem].filter(Boolean).map((problem) => (
        <p role="alert" key={problem}>
          {problem}
        </p>
      ))}
      {!synced && <p role="status">Checking Google for changes…</p>}
      {empty && synced && <p>This folder is empty.</p>}
      <ul className="files">
        {listing?.files.map((file) => (
          <li key={`${file.accountId}/${file.id}`}>
            <Name file={file} />
            <small>
              {emails && emails.size > 1 && (
                <span>{emails.get(file.accountId)}</span>
              )}
              {!file.isFolder && !file.webUrl && (
                <span>{formatBytes(file.size)}</span>
              )}
              <time dateTime={file.modified}>
                {dates.format(new Date(file.modified))}
              </time>
            </small>
          </li>
        ))}
      </ul>
    </section>
  );
}

function Name({ file }: { file: File }) {
  if (file.isFolder)
    return (
      <Link to={folderPath(file.accountId, file.id)}>
        <span aria-hidden="true">📁 </span>
        {file.name}
      </Link>
    );
  if (file.webUrl)
    return (
      <a href={file.webUrl} target="_blank" rel="noreferrer">
        <span aria-hidden="true">↗ </span>
        {file.name}
      </a>
    );
  return (
    <a
      href={`/api/accounts/${encode(file.accountId)}/files/${encode(file.id)}/content`}
      download
    >
      <span aria-hidden="true">📄 </span>
      {file.name}
    </a>
  );
}
