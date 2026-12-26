import { useCallback, useEffect, useState } from "react";
import { api, errorText } from "./api";
import { change } from "./FileMenu";
import type { File } from "./Files";

export function Trash() {
  const [files, setFiles] = useState<File[]>();
  const [problems, setProblems] = useState<string[]>([]);

  const load = useCallback(async () => {
    try {
      const answer: { files: File[]; problems: string[] } = await (
        await api("/trash")
      ).json();
      setFiles(answer.files);
      setProblems(answer.problems);
    } catch (error) {
      setProblems([errorText(error)]);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  async function restore(file: File) {
    try {
      await change(file, "restore");
      await load();
    } catch (error) {
      setProblems([errorText(error)]);
    }
  }

  return (
    <section>
      <h2>Trash</h2>
      <p>Google deletes these for good after 30 days.</p>
      {problems.map((problem) => (
        <p role="alert" key={problem}>
          {problem}
        </p>
      ))}
      {!files && problems.length === 0 && <p role="status">Loading…</p>}
      {files?.length === 0 && problems.length === 0 && (
        <p>The trash is empty.</p>
      )}
      <ul className="files">
        {files?.map((file) => (
          <li key={`${file.accountId}/${file.id}`}>
            <span>
              <span aria-hidden="true">{file.isFolder ? "📁 " : "📄 "}</span>
              {file.name}
            </span>
            <button
              type="button"
              aria-label={`Restore ${file.name}`}
              onClick={() => restore(file)}
            >
              Restore
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}
