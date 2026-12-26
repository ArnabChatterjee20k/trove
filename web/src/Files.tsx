import { type ChangeEvent, type FormEvent, useEffect, useState } from "react";
import type { AccountsAnswer } from "./Accounts";
import { api, errorText, fileAddress } from "./api";
import { change, FileMenu } from "./FileMenu";
import { formatBytes } from "./format";
import { goTo, Link, useQuery } from "./router";
import { makeFolder, uploads, useUploads } from "./uploads";
import { Viewer } from "./Viewer";

export interface File {
  accountId: string;
  id: string;
  name: string;
  isFolder: boolean;
  size: number;
  modified: string;
  webUrl?: string;
  hasPicture?: boolean;
  /** How the browser can show it; a page opens in a new tab. */
  preview?: "image" | "video" | "audio" | "page";
  /** The folders it is in, for search results that are not at the top. */
  location?: string;
}

interface Listing {
  /** What was asked for, so an older answer is never shown for something else. */
  from: string;
  problem?: string;
  path?: { id: string; name: string }[];
  files: File[];
  /** Whether the search found more than it shows. */
  more?: boolean;
}

const encode = encodeURIComponent;
const folderPath = (account: string, id: string) =>
  `/folder/${encode(account)}/${encode(id)}`;

/** Reads one part of an address. A broken one stays as it is. */
function decode(part: string): string {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
}

/** Whether the owner last chose pictures instead of a list, on this device. */
const viewKey = "trove-pictures";

const dates = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });

export function Files({ path }: { path: string }) {
  const [, page, first = "", second = ""] = path.split("/").map(decode);
  const words = useQuery().get("q") ?? "";
  const search = page === "search" ? words : "";
  const [account, folder] = page === "folder" ? [first, second] : ["", ""];
  let from = "/files";
  if (search) from = `/search?q=${encode(search)}`;
  else if (folder)
    from = `/files?account=${encode(account)}&folder=${encode(folder)}`;
  const [answer, setAnswer] = useState<Listing>();
  const listing = answer?.from === from ? answer : undefined;
  const [emails, setEmails] = useState<Map<string, string>>();
  const [problems, setProblems] = useState<string[]>([]);
  const [actionProblem, setActionProblem] = useState("");
  const [synced, setSynced] = useState(false);
  const [changes, setChanges] = useState(0);
  const [viewed, setViewed] = useState<File>();
  const [menu, setMenu] = useState<File>();
  const [moving, setMoving] = useState<File>();
  const [chosen, setChosen] = useState("");
  const [pictures, setPictures] = useState(
    () => localStorage.getItem(viewKey) === "yes",
  );
  const uploaded = useUploads().filter(
    ({ state }) => state === "done" || state === "unchanged",
  ).length;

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

  // Shows the saved list at once, and again when Google's changes are in
  // or an upload has finished.
  useEffect(() => {
    const stop = new AbortController();
    api(from, { signal: stop.signal })
      .then((response) => response.json())
      .then((found: Omit<Listing, "from">) => setAnswer({ ...found, from }))
      .catch((error) => {
        if (stop.signal.aborted) return;
        setAnswer({ from, files: [], problem: errorText(error) });
      });
    return () => stop.abort();
  }, [from, synced, uploaded, changes]);

  if (emails?.size === 0)
    return (
      <p>
        No Google account is connected yet.{" "}
        <Link to="/accounts">Connect one</Link>
      </p>
    );

  const target = { accountId: folder ? account : chosen, folderId: folder };

  function upload(event: ChangeEvent<HTMLInputElement>) {
    uploads.add(event.target.files ?? [], target);
    event.target.value = ""; // so the same file can be chosen again
  }

  async function newFolder() {
    const name = prompt("Name of the new folder")?.trim();
    if (!name) return;
    setActionProblem("");
    try {
      const made = await makeFolder(target, name);
      goTo(folderPath(made.accountId, made.folderId));
    } catch (error) {
      setActionProblem(errorText(error));
    }
  }

  async function moveHere(file: File) {
    setMoving(undefined); // a second click must not move it again
    setActionProblem("");
    try {
      await change(file, { parentId: folder });
      setChanges((count) => count + 1);
    } catch (error) {
      setMoving(file);
      setActionProblem(errorText(error));
    }
  }

  function switchView() {
    localStorage.setItem(viewKey, pictures ? "no" : "yes");
    setPictures(!pictures);
  }

  function find(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const words = new FormData(event.currentTarget).get("words");
    const wanted = String(words).trim();
    goTo(wanted ? `/search?q=${encode(wanted)}` : "/");
  }

  const empty = listing?.files.length === 0 && !listing.problem;
  return (
    <section>
      <search>
        <form className="search" onSubmit={find}>
          <input
            key={search}
            type="search"
            name="words"
            aria-label="Search by name"
            placeholder="Search by name"
            defaultValue={search}
          />
          <button type="submit">Search</button>
        </form>
      </search>
      <nav aria-label="Folders" className="crumbs">
        <Link to="/">All files</Link>
        {search && <span>Results for “{search}”</span>}
        {listing?.path?.map(({ id, name }) => (
          <Link key={id} to={folderPath(account, id)}>
            {name}
          </Link>
        ))}
        <button type="button" onClick={switchView}>
          {pictures ? "Show list" : "Show pictures"}
        </button>
      </nav>
      {!search && (
        <div className="actions">
          <label className="button">
            Upload files
            <input type="file" multiple onChange={upload} />
          </label>
          <label className="button">
            Upload folder
            <input type="file" webkitdirectory="" onChange={upload} />
          </label>
          <button type="button" onClick={newFolder}>
            New folder
          </button>
          {!folder && emails && emails.size > 1 && (
            <select
              aria-label="Account"
              value={chosen}
              onChange={(event) => setChosen(event.target.value)}
            >
              <option value="">to the account with the most space</option>
              {[...emails].map(([id, email]) => (
                <option key={id} value={id}>
                  to {email}
                </option>
              ))}
            </select>
          )}
        </div>
      )}
      {moving && (
        <div className="moving">
          <span>
            {folder && account !== moving.accountId
              ? `“${moving.name}” can only move within ${emails?.get(moving.accountId)}.`
              : `Open the folder “${moving.name}” should go to.`}
          </span>
          {!search && (!folder || account === moving.accountId) && (
            <button type="button" onClick={() => moveHere(moving)}>
              Move here
            </button>
          )}
          <button type="button" onClick={() => setMoving(undefined)}>
            Cancel
          </button>
        </div>
      )}
      {viewed && <Viewer file={viewed} onClose={() => setViewed(undefined)} />}
      {menu && (
        <FileMenu
          file={menu}
          onMove={() => {
            setMoving(menu);
            setMenu(undefined);
          }}
          onChanged={() => setChanges((count) => count + 1)}
          onClose={() => setMenu(undefined)}
        />
      )}
      {[...problems, actionProblem, listing?.problem ?? ""]
        .filter(Boolean)
        .map((problem) => (
          <p role="alert" key={problem}>
            {problem}
          </p>
        ))}
      {!synced && <p role="status">Checking Google for changes…</p>}
      {!listing && synced && <p role="status">Loading…</p>}
      {empty && synced && (
        <p>{search ? "Nothing has this name." : "This folder is empty."}</p>
      )}
      <ul className={pictures ? "files pictures" : "files"}>
        {listing?.files.map((file) => (
          <li key={`${file.accountId}/${file.id}`}>
            {pictures && <Picture key={file.modified} file={file} />}
            <Name file={file} onView={setViewed} />
            <small>
              {file.location && <span>in {file.location}</span>}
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
            <button
              type="button"
              className="more"
              aria-label={`Change ${file.name}`}
              onClick={() => setMenu(file)}
            >
              ⋯
            </button>
          </li>
        ))}
      </ul>
      {listing?.more && (
        <p>There are more results. Add a word to narrow them.</p>
      )}
    </section>
  );
}

/**
 * A file's thumbnail, or its symbol when there is none. The time in the address
 * stops the browser from showing the picture from before a change.
 */
function Picture({ file }: { file: File }) {
  const [missing, setMissing] = useState(!file.hasPicture);
  if (missing)
    return (
      <div className="picture" aria-hidden="true">
        {file.isFolder ? "📁" : "📄"}
      </div>
    );
  return (
    <img
      className="picture"
      src={`${fileAddress(file)}/thumbnail?v=${encode(file.modified)}`}
      alt=""
      loading="lazy"
      onError={() => setMissing(true)}
    />
  );
}

function Name({ file, onView }: { file: File; onView: (file: File) => void }) {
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
  if (file.preview)
    return (
      <a
        href={`${fileAddress(file)}/preview`}
        target="_blank"
        rel="noreferrer"
        onClick={(event) => {
          if (file.preview === "page" || event.ctrlKey || event.metaKey) return;
          event.preventDefault();
          onView(file);
        }}
      >
        <span aria-hidden="true">📄 </span>
        {file.name}
      </a>
    );
  return (
    <a href={`${fileAddress(file)}/content`} download>
      <span aria-hidden="true">📄 </span>
      {file.name}
    </a>
  );
}
